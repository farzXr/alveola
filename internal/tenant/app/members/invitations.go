package members

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	adminport "alveola/internal/admin/port"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// Invitations — приглашения организации (исходящий порт; реализация —
// internal/tenant/adapter/repo.InvitationRepo). Кроме FindByTokenHash,
// методы работают в транзакции с контекстом организации.
type Invitations interface {
	// Insert добавляет приглашение; domain.ErrInvitationExists — на адрес
	// уже действует приглашение.
	Insert(ctx context.Context, tx pgx.Tx, inv domain.Invitation) error
	// ExpireStale переводит просроченные к now действующие приглашения на
	// адрес в EXPIRED.
	ExpireStale(ctx context.Context, tx pgx.Tx, mac []byte, now time.Time) error
	// FindByTokenHash — под ролью alveola_invitation_reader (И-5):
	// идентификатор и организация действующего приглашения;
	// domain.ErrInvitationNotFound.
	FindByTokenHash(ctx context.Context, tx pgx.Tx, hash string) (id, tenantID uuid.UUID, err error)
	// GetForUpdate — приглашение с блокировкой строки;
	// domain.ErrInvitationNotFound.
	GetForUpdate(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Invitation, error)
	// MarkAccepted отмечает приглашение принятым.
	MarkAccepted(ctx context.Context, tx pgx.Tx, id uuid.UUID, at time.Time) error
	// Revoke отзывает действующее приглашение;
	// domain.ErrInvitationNotFound.
	Revoke(ctx context.Context, tx pgx.Tx, id uuid.UUID) error
	// List — страница приглашений.
	List(ctx context.Context, tx pgx.Tx, f InvitationFilter) ([]domain.Invitation, error)
}

// InvitationFilter — страница перечня приглашений: после After (uuid.Nil
// — с начала), не больше Limit, состояния на момент Now из Statuses
// (пусто — все).
type InvitationFilter struct {
	After    uuid.UUID
	Limit    int32
	Statuses []domain.InvitationStatus
	Now      time.Time
}

// Размер страницы перечней (alveola.common.v1.PageRequest).
const (
	defaultPageLimit = 50
	maxPageLimit     = 200
)

// pageLimit — размер страницы запроса: 0 — по умолчанию, больше предела —
// предел (proto: «не более 200»; REST отвергает такое значение раньше,
// в Gateway).
func pageLimit(limit int32) int32 {
	switch {
	case limit <= 0:
		return defaultPageLimit
	case limit > maxPageLimit:
		return maxPageLimit
	default:
		return limit
	}
}

var errNoSealer = errors.New("tenant: ключ запечатывания токенов приглашений не настроен")

// InviteUser — port.Tenant (FR-7, FR-8; US-201). В одной транзакции с
// контекстом организации:
//
//  1. приглашающий — активный участник; роль OWNER назначает только
//     владелец (domain.CanGrant);
//  2. адрес не принадлежит участнику; просроченные приглашения на него
//     переводятся в EXPIRED, действующее — отказ (409);
//  3. предел пользователей тарифа (FR-11a, US-214; R0.4.11): участники и
//     действующие приглашения занимают места; мест нет — 429
//     quota-exceeded с пределом и его значением, а не 409;
//  4. приглашение сохраняется с хешем токена;
//  5. в исходящую таблицу — запрос письма-приглашения службе доставки
//     (notifications.requested, шаблон INVITATION) с токеном,
//     запечатанным ключом платформы.
//
// Письмо уходит после фиксации транзакции и не теряется при отказе
// процесса (транзакционный outbox): приглашение без письма и письмо без
// приглашения невозможны.
func (s *Service) InviteUser(ctx context.Context, req port.InviteUserRequest) (port.InviteUserResponse, error) {
	if req.TenantID == uuid.Nil || req.InvitedByUserID == uuid.Nil {
		return port.InviteUserResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "организация и приглашающий обязательны", Code: "required",
		})
	}
	if s.sealer == nil {
		return port.InviteUserResponse{}, errNoSealer
	}
	token, hash, err := domain.NewInvitationToken(s.random)
	if err != nil {
		return port.InviteUserResponse{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return port.InviteUserResponse{}, fmt.Errorf("tenant: идентификатор приглашения: %w", err)
	}
	now := s.clock.Now()
	inv, err := domain.NewInvitation(id, req.TenantID, req.Email, req.Role, req.InvitedByUserID, hash, now)
	if err != nil {
		return port.InviteUserResponse{}, invalidInvitation(err)
	}
	sealed, err := s.sealer.Seal([]byte(token), []byte(id.String()))
	if err != nil {
		return port.InviteUserResponse{}, fmt.Errorf("tenant: запечатывание токена приглашения: %w", err)
	}
	if inv.SealedEmail, err = SealEmail(ctx, s.emails, req.TenantID, id, inv.Email); err != nil {
		return port.InviteUserResponse{}, err
	}
	err = s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		t, err := s.tenants.Current(ctx, tx)
		if err != nil {
			return err
		}
		actor, err := s.active(ctx, tx, req.InvitedByUserID)
		if err != nil {
			return err
		}
		if err := domain.CanGrant(actor.Role, "", inv.Role); err != nil {
			return err
		}
		member, err := s.repo.ActiveEmailExists(ctx, tx, inv.SealedEmail.MAC)
		if err != nil {
			return err
		}
		if member {
			return domain.ErrAlreadyMember
		}
		if err := s.invitations.ExpireStale(ctx, tx, inv.SealedEmail.MAC, now); err != nil {
			return err
		}
		usage, err := s.quota.CheckUser(ctx, tx)
		if err != nil {
			return err
		}
		if err := s.invitations.Insert(ctx, tx, inv); err != nil {
			return err
		}
		// Приглашение занимает место пользователя (CheckUser): перевело
		// занятое через порог предупреждения — письмо владельцам (FR-12,
		// R1.6.5), событием в той же транзакции.
		if port.WarningCrossed(usage.Current, usage.Limit) {
			if err := s.publishThreshold(ctx, tx, inv.TenantID, usage, now); err != nil {
				return err
			}
		}
		if err := s.requestInvitationEmail(ctx, tx, t, inv, sealed, now); err != nil {
			return err
		}
		// Журнал действий организации (FR-35a, R2.7.1): объект —
		// приглашение (пользователя до принятия ещё нет); адреса
		// приглашённого в записи нет.
		return adminport.PublishActivity(ctx, tx, s.events, adminport.UserActivity(inv.TenantID, req.InvitedByUserID,
			adminport.ActivityMemberInvited, adminport.TargetInvitation, inv.ID.String(), uuid.Nil, now))
	})
	if err != nil {
		return port.InviteUserResponse{}, inviteError(err)
	}
	return port.InviteUserResponse{Invitation: invitationInfo(inv, now)}, nil
}

// requestInvitationEmail публикует запрос письма-приглашения в
// транзакции tx: адресат — адрес приглашения, ключ идемпотентности —
// идентификатор приглашения (повтор события второго письма не даёт).
func (s *Service) requestInvitationEmail(ctx context.Context, tx pgx.Tx, t domain.Tenant, inv domain.Invitation,
	sealedToken []byte, now time.Time) error {
	channel, address := notificationport.ChannelEmail, inv.Email
	payload, err := json.Marshal(notificationport.NotificationRequested{
		RequestID: inv.ID,
		TenantID:  inv.TenantID,
		Template:  notificationport.TemplateInvitation,
		Recipient: notificationport.Recipient{Channel: &channel, Address: &address},
		Params: map[string]string{
			notificationport.ParamOrganizationName:      t.Name,
			notificationport.ParamRole:                  string(inv.Role),
			notificationport.ParamExpiresAt:             inv.ExpiresAt.UTC().Format(time.RFC3339),
			notificationport.ParamSealedInvitationToken: base64.RawURLEncoding.EncodeToString(sealedToken),
		},
		RequestedAt: msgbus.At(now),
	})
	if err != nil {
		return fmt.Errorf("tenant: тело запроса уведомления: %w", err)
	}
	return s.events.Publish(ctx, tx, msgbus.Event{
		Topic: notificationport.TopicNotificationRequested, Type: notificationport.EventTypeNotificationRequested,
		TenantID: inv.TenantID, Key: msgbus.PartitionKey(inv.TenantID, uuid.Nil), Payload: payload, OccurredAt: now,
	})
}

// publishThreshold публикует usage.threshold.reached ресурса users в
// транзакции tx: занятое после приглашения — usage.Current + 1.
func (s *Service) publishThreshold(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, usage domain.Usage, now time.Time) error {
	payload, err := json.Marshal(port.UsageThresholdReached{
		TenantID: tenantID, Resource: port.UsageResourceUsers, Current: usage.Current + 1, Limit: usage.Limit,
		ReachedAt: msgbus.At(now),
	})
	if err != nil {
		return fmt.Errorf("tenant: тело события порога: %w", err)
	}
	return s.events.Publish(ctx, tx, msgbus.Event{
		Topic: port.TopicUsageThresholdReached, Type: port.EventTypeUsageThresholdReached,
		TenantID: tenantID, Key: msgbus.PartitionKey(tenantID, uuid.Nil), Payload: payload, OccurredAt: now,
	})
}

// minTokenLength — короче токен не бывает (контракт: minLength 32); такой
// запрос не доходит до хранилища.
const minTokenLength = 32

// AcceptInvitation — port.Tenant (FR-7; US-201). Приглашённый вошёл
// (учётная запись создана им самим на странице провайдера, как при
// регистрации организации — UC_ACCEPT_INVITE включает UC_LOGIN) и
// предъявляет токен из письма:
//
//  1. под ролью alveola_invitation_reader (И-5) по хешу токена находится
//     действующее приглашение и его организация: контекста у
//     принимающего нет;
//  2. в транзакции с контекстом этой организации приглашение
//     блокируется и перепроверяется (не истекло, не принято); адрес
//     учётной записи обязан совпадать с адресом приглашения;
//  3. предел пользователей тарифа (R0.4.11): место приглашения учтено
//     при приглашении, но предел мог уменьшиться — участников не больше
//     предела, иначе 429 quota-exceeded;
//  4. пользователь становится активным участником с ролью приглашения,
//     приглашение — принятым, в исходящую таблицу — tenant.member.changed
//     (ADDED): по нему Identity & Access привязывает учётную запись к
//     организации (атрибут tenant_id, R0.4.3).
//
// Пользователь, уже состоящий в организации (этой или другой), —
// apperr.Conflict: первичный ключ tenants.users — пользователь, токен
// несёт одну организацию. Приглашение при этом остаётся действующим.
func (s *Service) AcceptInvitation(ctx context.Context, req port.AcceptInvitationRequest) (port.AcceptInvitationResponse, error) {
	userID, err := uuid.Parse(req.IdpSubjectID)
	if err != nil {
		return port.AcceptInvitationResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/idp_subject_id", Detail: "субъект должен быть идентификатором пользователя", Code: "invalid-format",
		})
	}
	token := strings.TrimSpace(req.InvitationToken)
	email, emailErr := domain.NormalizeEmail(req.Email)
	if len(token) < minTokenLength || emailErr != nil {
		return port.AcceptInvitationResponse{}, apperr.Wrap(apperr.NotFound, domain.ErrInvitationNotFound)
	}
	var id, tenantID uuid.UUID
	// И-5 tenant-isolation.md: поиск приглашения по хешу токена без
	// контекста организации.
	err = s.pool.InSystemTx(ctx, pg.RoleInvitationReader, func(tx pgx.Tx) (err error) {
		id, tenantID, err = s.invitations.FindByTokenHash(ctx, tx, domain.HashInvitationToken(token))
		return err
	})
	if err != nil {
		return port.AcceptInvitationResponse{}, acceptError(err)
	}
	// Учётная запись, уже привязанная к организации (вход через
	// корпоративного провайдера, R1.8.3), принимает только приглашение
	// своей организации: tenant_id её токена выставляет Keycloak по
	// псевдониму провайдера при каждом входе, и участие в другой
	// организации было бы невыразимо в токене.
	if req.AccountTenantID != uuid.Nil && req.AccountTenantID != tenantID {
		return port.AcceptInvitationResponse{}, acceptError(domain.ErrUserHasTenant)
	}
	now := s.clock.Now()
	// Адрес учётной записи — шифротекстом участника и имитовставкой: ею же
	// сверяется адрес приглашения (FR-28c — открытого адреса приглашения в
	// хранилище нет).
	sealed, err := SealEmail(ctx, s.emails, tenantID, userID, email)
	if err != nil {
		return port.AcceptInvitationResponse{}, err
	}
	var m domain.Member
	err = s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		inv, err := s.invitations.GetForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		if !inv.Acceptable(now) || !s.emails.Equal(inv.SealedEmail.MAC, sealed.MAC) {
			return domain.ErrInvitationNotFound
		}
		if _, err := s.quota.CheckUserAccept(ctx, tx); err != nil {
			return err
		}
		m = domain.NewInvitedMember(inv, userID, email, req.DisplayName, now)
		m.SealedEmail = sealed
		if err := s.repo.Insert(ctx, tx, m); err != nil {
			return err
		}
		if err := s.invitations.MarkAccepted(ctx, tx, inv.ID, now); err != nil {
			return err
		}
		return s.memberChanged(ctx, tx, m, port.MemberAdded, nil, now)
	})
	if err != nil {
		return port.AcceptInvitationResponse{}, acceptError(err)
	}
	return port.AcceptInvitationResponse{Membership: membershipInfo(m)}, nil
}

// RevokeInvitation — port.Tenant: отзыв действующего приглашения
// (в том числе просроченного, но ещё не переведённого в EXPIRED).
// Принятое, отозванное, чужое и несуществующее — apperr.NotFound.
func (s *Service) RevokeInvitation(ctx context.Context, req port.RevokeInvitationRequest) (port.RevokeInvitationResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.RevokeInvitationResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
		})
	}
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		return s.invitations.Revoke(ctx, tx, req.InvitationID)
	})
	if errors.Is(err, domain.ErrInvitationNotFound) {
		return port.RevokeInvitationResponse{}, apperr.Wrap(apperr.NotFound, err)
	}
	if err != nil {
		return port.RevokeInvitationResponse{}, fmt.Errorf("tenant: отзыв приглашения: %w", err)
	}
	return port.RevokeInvitationResponse{Revoked: true}, nil
}

// ListInvitations — port.Tenant: приглашения в порядке создания.
// Курсор — непрозрачная строка из NextCursor предыдущей страницы;
// нераспознанный курсор — пустая последняя страница (курсор указывает
// за конец перечня), а не ошибка: клиенту курсор непрозрачен, и
// различать «неверный» и «исчерпанный» ему незачем.
func (s *Service) ListInvitations(ctx context.Context, req port.ListInvitationsRequest) (port.ListInvitationsResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.ListInvitationsResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
		})
	}
	after, ok := decodeIDCursor(req.Page.Cursor)
	if !ok {
		return port.ListInvitationsResponse{Invitations: []port.InvitationInfo{}}, nil
	}
	limit := pageLimit(req.Page.Limit)
	now := s.clock.Now()
	var list []domain.Invitation
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		// На одну строку больше страницы: так известно, есть ли следующая.
		list, err = s.invitations.List(ctx, tx, InvitationFilter{
			After: after, Limit: limit + 1, Statuses: req.Statuses, Now: now,
		})
		return err
	})
	if err != nil {
		return port.ListInvitationsResponse{}, fmt.Errorf("tenant: перечень приглашений: %w", err)
	}
	out := port.ListInvitationsResponse{Invitations: make([]port.InvitationInfo, 0, min(len(list), int(limit)))}
	for i, inv := range list {
		if i == int(limit) {
			out.Page.NextCursor = encodeIDCursor(list[i-1].ID)
			break
		}
		// Адрес — расшифровкой после транзакции (FR-28c, R0.10.8).
		if inv.Email, err = s.openEmail(ctx, req.TenantID, inv.ID, inv.SealedEmail); err != nil {
			return port.ListInvitationsResponse{}, err
		}
		out.Invitations = append(out.Invitations, invitationInfo(inv, now))
	}
	return out, nil
}

// encodeIDCursor и decodeIDCursor — курсор перечня по идентификатору
// UUIDv7: base64url его байтов. Пустой курсор — начало перечня.
func encodeIDCursor(id uuid.UUID) string { return base64.RawURLEncoding.EncodeToString(id[:]) }

func decodeIDCursor(c string) (uuid.UUID, bool) {
	if c == "" {
		return uuid.Nil, true
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil || len(b) != len(uuid.UUID{}) {
		return uuid.Nil, false
	}
	return uuid.UUID(b), true
}

// active — активный участник организации контекста; иначе
// domain.ErrMemberNotFound.
func (s *Service) active(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (domain.Member, error) {
	m, err := s.repo.Get(ctx, tx, userID)
	if err != nil {
		return domain.Member{}, err
	}
	if m.Status != domain.MemberActive {
		return domain.Member{}, domain.ErrMemberNotFound
	}
	return m, nil
}

// memberChanged — следствия изменения участника m в транзакции tx: событие
// tenant.member.changed и отношение движка авторизации (R1.3.2) — роль
// после добавления и смены роли, удаление всех отношений после
// исключения. Одно место для обоих: событие без отношения (или наоборот)
// разводило бы домен и движок (R-4).
func (s *Service) memberChanged(ctx context.Context, tx pgx.Tx, m domain.Member, kind port.MemberChangeKind,
	previous *domain.OrgRole, now time.Time) error {
	var err error
	// Исключение и снятие роли уровня организации (пустая роль, R1.3.6) —
	// удаление отношений с организацией.
	if kind == port.MemberRemoved || m.Role == "" {
		err = s.relations.RemoveOrgMember(ctx, tx, m.TenantID, m.UserID)
	} else {
		err = s.relations.SetOrgRole(ctx, tx, m.TenantID, m.UserID, authz.OrgRole(m.Role))
	}
	if err != nil {
		return err
	}
	return publishMemberChanged(ctx, tx, s.events, m, kind, previous, now)
}

// publishMemberChanged публикует tenant.member.changed об участнике m в
// транзакции tx изменения.
func publishMemberChanged(ctx context.Context, tx pgx.Tx, events msgbus.Publisher, m domain.Member,
	kind port.MemberChangeKind, previous *domain.OrgRole, now time.Time) error {
	// Отзыв прав (R1.3.11): исключение либо понижение роли организации,
	// включая её снятие.
	revoked := kind == port.MemberRemoved || (previous != nil && m.Role.Rank() < previous.Rank())
	payload, err := json.Marshal(port.TenantMemberChanged{
		TenantID: m.TenantID, UserID: m.UserID, ChangeKind: kind,
		OrgRole: m.Role, PreviousOrgRole: previous, Revoked: revoked, ChangedAt: msgbus.At(now),
	})
	if err != nil {
		return fmt.Errorf("tenant: тело события: %w", err)
	}
	return events.Publish(ctx, tx, msgbus.Event{
		Topic: port.TopicTenantMemberChanged, Type: port.EventTypeTenantMemberChanged,
		TenantID: m.TenantID, Key: msgbus.PartitionKey(m.TenantID, uuid.Nil), Payload: payload, OccurredAt: now,
	})
}

func invitationInfo(inv domain.Invitation, now time.Time) port.InvitationInfo {
	return port.InvitationInfo{
		InvitationID: inv.ID,
		TenantID:     inv.TenantID,
		Email:        inv.Email,
		Role:         inv.Role,
		Status:       inv.EffectiveStatus(now),
		ExpiresAt:    inv.ExpiresAt,
		AcceptedAt:   inv.AcceptedAt,
	}
}

func membershipInfo(m domain.Member) port.MembershipInfo {
	return port.MembershipInfo{
		TenantID: m.TenantID, UserID: m.UserID, Email: m.Email, DisplayName: m.DisplayName,
		Role: m.Role, Status: m.Status, JoinedAt: m.JoinedAt,
	}
}

// invalidInvitation — ошибка проверки входа приглашения с полем
// нарушения (имена полей — InvitationRequest контракта).
func invalidInvitation(err error) error {
	var v apperr.Violation
	switch {
	case errors.Is(err, domain.ErrInvalidEmail):
		v = apperr.Violation{Pointer: "/email", Detail: "неверный адрес электронной почты", Code: "invalid-format"}
	case errors.Is(err, domain.ErrInvalidRole):
		v = apperr.Violation{Pointer: "/role", Detail: "неизвестная роль", Code: "invalid-enum"}
	default:
		return err
	}
	return &apperr.Error{Kind: apperr.Invalid, Err: err, Violations: []apperr.Violation{v}}
}

func inviteError(err error) error {
	switch {
	case errors.Is(err, domain.ErrTenantNotFound), errors.Is(err, domain.ErrMemberNotFound):
		return apperr.Wrap(apperr.NotFound, err)
	case errors.Is(err, domain.ErrOwnerRoleRequiresOwner):
		return apperr.Wrap(apperr.Forbidden, err)
	case errors.Is(err, domain.ErrAlreadyMember), errors.Is(err, domain.ErrInvitationExists):
		return apperr.Wrap(apperr.Conflict, err)
	default:
		return fmt.Errorf("tenant: приглашение: %w", err)
	}
}

func acceptError(err error) error {
	switch {
	case errors.Is(err, domain.ErrInvitationNotFound):
		return apperr.Wrap(apperr.NotFound, err)
	case errors.Is(err, domain.ErrUserHasTenant):
		return apperr.Wrap(apperr.Conflict, err)
	default:
		return fmt.Errorf("tenant: приём приглашения: %w", err)
	}
}
