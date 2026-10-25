//go:build integration

package app_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// invite приглашает адрес от участника by и возвращает приглашение и
// токен из запроса письма в исходящей таблице (распечатанный тем же
// ключом, что у службы доставки).
func invite(t *testing.T, e *env, tenant, by uuid.UUID, email string, role port.OrgRole) (port.InvitationInfo, string) {
	t.Helper()
	resp, err := e.svc.InviteUser(t.Context(), port.InviteUserRequest{TenantID: tenant, Email: email, Role: role, InvitedByUserID: by})
	require.NoError(t, err)
	return resp.Invitation, invitationToken(t, e, resp.Invitation.InvitationID)
}

// invitationRequest — запрос письма-приглашения id из tenants.outbox.
func invitationRequest(t *testing.T, e *env, id uuid.UUID) notificationport.NotificationRequested {
	t.Helper()
	admin, err := pgx.Connect(t.Context(), e.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, admin.Close(context.Background())) }()
	var payload []byte
	require.NoError(t, admin.QueryRow(t.Context(), `
		SELECT payload FROM tenants.outbox WHERE topic = $1 AND payload->>'request_id' = $2`,
		notificationport.TopicNotificationRequested, id.String()).Scan(&payload))
	var req notificationport.NotificationRequested
	require.NoError(t, json.Unmarshal(payload, &req))
	return req
}

func invitationToken(t *testing.T, e *env, id uuid.UUID) string {
	t.Helper()
	req := invitationRequest(t, e, id)
	sealed, err := base64.RawURLEncoding.DecodeString(req.Params[notificationport.ParamSealedInvitationToken])
	require.NoError(t, err)
	token, err := e.cipher.Open(sealed, []byte(id.String()))
	require.NoError(t, err)
	return string(token)
}

func accept(t *testing.T, e *env, token string, user uuid.UUID, email string) (port.AcceptInvitationResponse, error) {
	t.Helper()
	return e.svc.AcceptInvitation(t.Context(), port.AcceptInvitationRequest{
		InvitationToken: token, IdpSubjectID: user.String(), Email: email, DisplayName: "Пётр Иванов",
	})
}

// US-201 (уровень модуля): владелец приглашает коллегу с ролью Admin —
// приглашение со сроком 7 дней хранит только хеш токена, в той же
// транзакции — запрос письма службе доставки с запечатанным токеном.
// Приглашённый принимает приглашение токеном из письма: активный участник
// с ролью ADMIN, приглашение принято, событие tenant.member.changed
// (ADDED); источник ролей движка авторизации отдаёт ADMIN — доступ
// ограничен ролью Admin.
func TestUS201_InviteAndAccept(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)

	inv, token := invite(t, e, tn.TenantID, owner, "Colleague@Example.Test", port.RoleAdmin)
	assert.Equal(t, "colleague@example.test", inv.Email)
	assert.Equal(t, port.RoleAdmin, inv.Role)
	assert.Equal(t, port.InvitationPending, inv.Status)
	assert.Equal(t, e.clock.Now().Add(7*24*time.Hour), inv.ExpiresAt)
	assert.Equal(t, byte(7), byte(inv.InvitationID.Version()))

	// В хранилище — хеш, а токена нет нигде: ни в строке приглашения, ни
	// в теле события (там он запечатан).
	req := invitationRequest(t, e, inv.InvitationID)
	assert.Equal(t, notificationport.TemplateInvitation, req.Template)
	require.NotNil(t, req.Recipient.Address)
	assert.Equal(t, "colleague@example.test", *req.Recipient.Address)
	assert.Equal(t, notificationport.ChannelEmail, *req.Recipient.Channel)
	assert.Nil(t, req.Recipient.UserID)
	assert.Equal(t, "Гимназия № 1", req.Params[notificationport.ParamOrganizationName])
	assert.Equal(t, "ADMIN", req.Params[notificationport.ParamRole])
	assert.Len(t, token, 43)
	admin, err := pgx.Connect(ctx, e.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, admin.Close(context.Background())) }()
	var hash string
	var leaks int
	require.NoError(t, admin.QueryRow(ctx, `SELECT token_hash FROM tenants.invitations WHERE invitation_id = $1`,
		inv.InvitationID).Scan(&hash))
	assert.Equal(t, domain.HashInvitationToken(token), hash)
	require.NoError(t, admin.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM tenants.invitations WHERE row_to_json(invitations)::text LIKE '%' || $1 || '%')
		     + (SELECT count(*) FROM tenants.outbox WHERE payload::text LIKE '%' || $1 || '%')`, token).Scan(&leaks))
	assert.Zero(t, leaks, "токен в открытом виде не хранится")

	colleague := uuid.New()
	e.clock.Advance(time.Hour)
	resp, err := accept(t, e, token, colleague, "colleague@example.test")
	require.NoError(t, err)
	assert.Equal(t, port.MembershipInfo{
		TenantID: tn.TenantID, UserID: colleague, Email: "colleague@example.test", DisplayName: "Пётр Иванов",
		Role: port.RoleAdmin, Status: port.MemberStatusActive, JoinedAt: e.clock.Now(),
	}, resp.Membership)

	var status string
	var acceptedAt time.Time
	require.NoError(t, admin.QueryRow(ctx, `SELECT status, accepted_at FROM tenants.invitations WHERE invitation_id = $1`,
		inv.InvitationID).Scan(&status, &acceptedAt))
	assert.Equal(t, "ACCEPTED", status)
	assert.Equal(t, e.clock.Now(), acceptedAt.UTC())
	var payload []byte
	require.NoError(t, admin.QueryRow(ctx, `
		SELECT payload FROM tenants.outbox WHERE topic = $1 AND payload->>'user_id' = $2`,
		port.TopicTenantMemberChanged, colleague.String()).Scan(&payload))
	var ev port.TenantMemberChanged
	require.NoError(t, json.Unmarshal(payload, &ev))
	assert.Equal(t, port.MemberAdded, ev.ChangeKind)
	assert.Equal(t, port.RoleAdmin, ev.OrgRole)

	roles, err := e.svc.RoleSource().Roles(ctx, tn.TenantID, colleague)
	require.NoError(t, err)
	assert.Equal(t, authz.Roles{Org: authz.OrgAdmin}, roles, "решения о доступе — по роли Admin")

	// Повторный приём того же токена — 404: приглашение использовано.
	_, err = accept(t, e, token, uuid.New(), "colleague@example.test")
	assert.True(t, apperr.Is(err, apperr.NotFound), "%v", err)
}

// Отказы приёма: неверный, короткий, истёкший и отозванный токен, адрес
// учётной записи не адрес приглашения — 404 (неразличимо); пользователь
// уже состоит в организации — 409, а приглашение остаётся действующим.
func TestAcceptInvitation_Rejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := uuid.New()
	tn := register(t, e, owner)
	notFound := func(err error) { t.Helper(); assert.True(t, apperr.Is(err, apperr.NotFound), "%v", err) }

	_, token := invite(t, e, tn.TenantID, owner, "a@example.test", port.RoleViewer)
	_, err := accept(t, e, token, uuid.New(), "other@example.test")
	notFound(err)
	_, err = accept(t, e, strings.Repeat("x", 43), uuid.New(), "a@example.test")
	notFound(err)
	_, err = accept(t, e, "short", uuid.New(), "a@example.test")
	notFound(err)

	// Пользователь другой организации (владелец второй) — 409.
	other := uuid.New()
	register(t, e, other)
	_, err = accept(t, e, token, other, "a@example.test")
	assert.True(t, apperr.Is(err, apperr.Conflict), "%v", err)
	// Учётная запись входа через SSO другой организации (R1.8.3): привязана к
	// ней утверждением tenant_id — приглашение чужой организации 409; своей
	// — принимает.
	fed := uuid.New()
	_, err = e.svc.AcceptInvitation(t.Context(), port.AcceptInvitationRequest{InvitationToken: token,
		IdpSubjectID: fed.String(), Email: "a@example.test", AccountTenantID: uuid.New()})
	assert.True(t, apperr.Is(err, apperr.Conflict), "%v", err)
	_, err = e.svc.AcceptInvitation(t.Context(), port.AcceptInvitationRequest{InvitationToken: token,
		IdpSubjectID: fed.String(), Email: "a@example.test", AccountTenantID: tn.TenantID})
	require.NoError(t, err, "после отказа 409 приглашение действует; своя организация принимается")

	// Отозванное и истёкшее.
	revoked, rtoken := invite(t, e, tn.TenantID, owner, "b@example.test", port.RoleViewer)
	_, err = e.svc.RevokeInvitation(t.Context(), port.RevokeInvitationRequest{
		InvitationID: revoked.InvitationID, TenantID: tn.TenantID, RevokedByUserID: owner,
	})
	require.NoError(t, err)
	_, err = accept(t, e, rtoken, uuid.New(), "b@example.test")
	notFound(err)

	_, etoken := invite(t, e, tn.TenantID, owner, "c@example.test", port.RoleViewer)
	e.clock.Advance(domain.InvitationTTL)
	_, err = accept(t, e, etoken, uuid.New(), "c@example.test")
	notFound(err)
}

// Правила приглашения: действующее приглашение на адрес — 409, после
// истечения срока адрес приглашается снова; адрес участника — 409;
// администратор не назначает роль Owner (403), владелец — назначает;
// роль не указана — VIEWER; неверный адрес — 422.
func TestInviteUser_Rules(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	setUserLimit(t, e, tn.TenantID, 10, 30*24*time.Hour) // мест больше, чем у пробного тарифа (R0.4.11)

	first, _ := invite(t, e, tn.TenantID, owner, "dup@example.test", "")
	assert.Equal(t, port.RoleViewer, first.Role, "роль по умолчанию — Viewer")
	_, err := e.svc.InviteUser(ctx, port.InviteUserRequest{TenantID: tn.TenantID, Email: "DUP@example.test", InvitedByUserID: owner})
	assert.True(t, apperr.Is(err, apperr.Conflict), "второе действующее приглашение: %v", err)
	e.clock.Advance(domain.InvitationTTL + time.Second)
	second, _ := invite(t, e, tn.TenantID, owner, "dup@example.test", "")
	assert.NotEqual(t, first.InvitationID, second.InvitationID, "после истечения — новое приглашение")

	_, err = e.svc.InviteUser(ctx, port.InviteUserRequest{TenantID: tn.TenantID, Email: "owner@example.test", InvitedByUserID: owner})
	assert.True(t, apperr.Is(err, apperr.Conflict), "адрес участника: %v", err)

	_, atoken := invite(t, e, tn.TenantID, owner, "admin@example.test", port.RoleAdmin)
	adminID := uuid.New()
	_, err = accept(t, e, atoken, adminID, "admin@example.test")
	require.NoError(t, err)
	_, err = e.svc.InviteUser(ctx, port.InviteUserRequest{TenantID: tn.TenantID, Email: "boss@example.test", Role: port.RoleOwner, InvitedByUserID: adminID})
	assert.True(t, apperr.Is(err, apperr.Forbidden), "администратор не назначает владельца: %v", err)
	_, err = e.svc.InviteUser(ctx, port.InviteUserRequest{TenantID: tn.TenantID, Email: "op@example.test", Role: port.RoleOperator, InvitedByUserID: adminID})
	require.NoError(t, err, "администратор приглашает остальные роли")
	co, _ := invite(t, e, tn.TenantID, owner, "co-owner@example.test", port.RoleOwner)
	assert.Equal(t, port.RoleOwner, co.Role)

	_, err = e.svc.InviteUser(ctx, port.InviteUserRequest{TenantID: tn.TenantID, Email: "не адрес", InvitedByUserID: owner})
	require.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
	assert.Equal(t, "/email", apperr.ViolationsOf(err)[0].Pointer)
	_, err = e.svc.InviteUser(ctx, port.InviteUserRequest{TenantID: tn.TenantID, Email: "x@example.test", InvitedByUserID: uuid.New()})
	assert.True(t, apperr.Is(err, apperr.NotFound), "приглашающий не участник: %v", err)
}

// Изоляция (FR-51): приглашение чужой организации не отзывается и не
// видно в перечне; отказ неотличим от несуществующего приглашения.
// Отзыв принятого — тоже 404.
func TestRevokeInvitation_Isolation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ownerA, ownerB := uuid.New(), uuid.New()
	a, b := register(t, e, ownerA), register(t, e, ownerB)
	invB, tokenB := invite(t, e, b.TenantID, ownerB, "b@example.test", port.RoleViewer)

	_, foreign := e.svc.RevokeInvitation(t.Context(), port.RevokeInvitationRequest{InvitationID: invB.InvitationID, TenantID: a.TenantID})
	_, missing := e.svc.RevokeInvitation(t.Context(), port.RevokeInvitationRequest{InvitationID: uuid.New(), TenantID: a.TenantID})
	assert.True(t, apperr.Is(foreign, apperr.NotFound), "%v", foreign)
	assert.True(t, apperr.Is(missing, apperr.NotFound), "%v", missing)
	assert.Equal(t, apperr.KindOf(foreign), apperr.KindOf(missing))

	list, err := e.svc.ListInvitations(t.Context(), port.ListInvitationsRequest{TenantID: a.TenantID})
	require.NoError(t, err)
	assert.Empty(t, list.Invitations, "чужие приглашения не видны")

	_, err = accept(t, e, tokenB, uuid.New(), "b@example.test")
	require.NoError(t, err)
	_, err = e.svc.RevokeInvitation(t.Context(), port.RevokeInvitationRequest{InvitationID: invB.InvitationID, TenantID: b.TenantID})
	assert.True(t, apperr.Is(err, apperr.NotFound), "принятое не отзывается: %v", err)
}

// Перечень: порядок создания, страницы по курсору, фильтр по состоянию
// на момент чтения (просроченное действующее — истёкшее); нераспознанный
// курсор — пустая последняя страница.
func TestListInvitations_Pages(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := uuid.New()
	tn := register(t, e, owner)
	setUserLimit(t, e, tn.TenantID, 10, 30*24*time.Hour) // мест больше, чем у пробного тарифа (R0.4.11)
	var ids []uuid.UUID
	for _, email := range []string{"1@example.test", "2@example.test", "3@example.test"} {
		inv, _ := invite(t, e, tn.TenantID, owner, email, "")
		ids = append(ids, inv.InvitationID)
	}
	e.clock.Advance(domain.InvitationTTL)
	inv, _ := invite(t, e, tn.TenantID, owner, "4@example.test", "")
	ids = append(ids, inv.InvitationID)

	page1, err := e.svc.ListInvitations(t.Context(), port.ListInvitationsRequest{TenantID: tn.TenantID, Page: port.PageRequest{Limit: 3}})
	require.NoError(t, err)
	require.Len(t, page1.Invitations, 3)
	assert.Equal(t, ids[:3], []uuid.UUID{page1.Invitations[0].InvitationID, page1.Invitations[1].InvitationID, page1.Invitations[2].InvitationID})
	assert.Equal(t, port.InvitationExpired, page1.Invitations[0].Status, "просроченное отображается истёкшим")
	require.NotEmpty(t, page1.Page.NextCursor)
	page2, err := e.svc.ListInvitations(t.Context(), port.ListInvitationsRequest{TenantID: tn.TenantID,
		Page: port.PageRequest{Cursor: page1.Page.NextCursor, Limit: 3}})
	require.NoError(t, err)
	require.Len(t, page2.Invitations, 1)
	assert.Equal(t, ids[3], page2.Invitations[0].InvitationID)
	assert.Empty(t, page2.Page.NextCursor, "последняя страница")

	pending, err := e.svc.ListInvitations(t.Context(), port.ListInvitationsRequest{TenantID: tn.TenantID,
		Statuses: []port.InvitationStatus{port.InvitationPending}})
	require.NoError(t, err)
	require.Len(t, pending.Invitations, 1)
	assert.Equal(t, ids[3], pending.Invitations[0].InvitationID)
	expired, err := e.svc.ListInvitations(t.Context(), port.ListInvitationsRequest{TenantID: tn.TenantID,
		Statuses: []port.InvitationStatus{port.InvitationExpired}})
	require.NoError(t, err)
	assert.Len(t, expired.Invitations, 3)

	bad, err := e.svc.ListInvitations(t.Context(), port.ListInvitationsRequest{TenantID: tn.TenantID, Page: port.PageRequest{Cursor: "не курсор"}})
	require.NoError(t, err)
	assert.Empty(t, bad.Invitations)
}

// Два одновременных приёма одного токена разными пользователями: ровно
// один становится участником (блокировка строки приглашения).
func TestAcceptInvitation_Concurrent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := uuid.New()
	tn := register(t, e, owner)
	_, token := invite(t, e, tn.TenantID, owner, "race@example.test", "")

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.svc.AcceptInvitation(context.Background(), port.AcceptInvitationRequest{
				InvitationToken: token, IdpSubjectID: uuid.NewString(), Email: "race@example.test",
			})
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}()
	}
	wg.Wait()
	var ok, notFound int
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case apperr.Is(err, apperr.NotFound):
			notFound++
		default:
			t.Errorf("неожиданная ошибка: %v", err)
		}
	}
	assert.Equal(t, 1, ok)
	assert.Equal(t, 1, notFound)
}
