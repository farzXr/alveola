package httpin_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// do — запрос с токеном и телом JSON.
func (e *env) do(t *testing.T, method, path, token, body string) (int, http.Header, []byte) {
	t.Helper()
	var r io.Reader = http.NoBody
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, e.srv.URL+path, r)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, out
}

// role — пользователь — участник любой организации с ролью r.
func (e *env) role(r authz.OrgRole) {
	e.roles.EXPECT().Roles(mock.Anything, mock.Anything, mock.Anything).Return(authz.Roles{Org: r}, nil).Maybe()
}

func problemOf(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var p map[string]any
	require.NoError(t, json.Unmarshal(body, &p), string(body))
	delete(p, "traceId")
	return p
}

// US-201 (Gateway): приглашение с ролью Admin от владельца — 201,
// Location нового приглашения, приглашающий и организация — из токена,
// роль — в перечне порта; токена в ответе нет.
func TestCreateInvitation_Created(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user, invID := uuid.New(), uuid.New(), uuid.New()
	expires := time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC)
	e.tenants.EXPECT().InviteUser(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.InviteUserRequest) (tenantport.InviteUserResponse, error) {
			assert.Equal(t, tenantport.InviteUserRequest{
				TenantID: tenant, Email: "admin@example.test", Role: tenantport.RoleAdmin, InvitedByUserID: user,
			}, req)
			return tenantport.InviteUserResponse{Invitation: tenantport.InvitationInfo{
				InvitationID: invID, TenantID: tenant, Email: "admin@example.test", Role: tenantport.RoleAdmin,
				Status: tenantport.InvitationPending, ExpiresAt: expires,
			}}, nil
		}).Once()

	status, h, body := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/invitations",
		e.idp.Token(t, user, tenant), `{"email":"admin@example.test","role":"admin"}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	assert.Equal(t, "/api/v1/organizations/"+tenant.String()+"/invitations/"+invID.String(), h.Get("Location"))
	assert.JSONEq(t, `{"id":"`+invID.String()+`","email":"admin@example.test","role":"admin",
		"status":"pending","expiresAt":"2026-10-10T09:00:00Z"}`, string(body))
}

// Роль не указана — в порт уходит пустая (VIEWER назначает модуль tenant,
// 10e/08 defaultRole).
func TestCreateInvitation_DefaultRole(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgAdmin)
	tenant, user := uuid.New(), uuid.New()
	e.tenants.EXPECT().InviteUser(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.InviteUserRequest) (tenantport.InviteUserResponse, error) {
			assert.Empty(t, req.Role)
			return tenantport.InviteUserResponse{Invitation: tenantport.InvitationInfo{
				InvitationID: uuid.New(), Email: req.Email, Role: tenantport.RoleViewer, Status: tenantport.InvitationPending,
			}}, nil
		}).Once()
	status, _, body := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/invitations",
		e.idp.Token(t, user, tenant), `{"email":"viewer@example.test"}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	assert.Contains(t, string(body), `"role":"viewer"`)
}

// Право organization.administer: Operator и Viewer организации видят её
// (403, а не 404), но приглашать не могут; чужая организация — 404 с тем
// же телом, что у несуществующей (FR-51); отказ модуля — по его виду.
func TestInvitations_AccessAndErrors(t *testing.T) {
	t.Parallel()
	tenant, user := uuid.New(), uuid.New()
	path := "/api/v1/organizations/" + tenant.String() + "/invitations"

	t.Run("оператор", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.role(authz.OrgOperator)
		status, _, body := e.do(t, http.MethodPost, path, e.idp.Token(t, user, tenant), `{"email":"x@example.test"}`)
		assert.Equal(t, http.StatusForbidden, status, string(body))
		status, _, _ = e.get(t, path, e.idp.Token(t, user, tenant))
		assert.Equal(t, http.StatusForbidden, status)
	})
	t.Run("чужая организация", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.owner()
		foreign, _, fbody := e.do(t, http.MethodDelete, path+"/"+uuid.NewString(), e.idp.Token(t, user, uuid.New()), "")
		e.tenants.EXPECT().RevokeInvitation(mock.Anything, mock.Anything).
			Return(tenantport.RevokeInvitationResponse{}, apperr.Wrap(apperr.NotFound, assert.AnError)).Once()
		missing, _, mbody := e.do(t, http.MethodDelete, path+"/"+uuid.NewString(), e.idp.Token(t, user, tenant), "")
		bad, _, bbody := e.do(t, http.MethodDelete, path+"/не-идентификатор", e.idp.Token(t, user, tenant), "")
		assert.Equal(t, http.StatusNotFound, foreign)
		assert.Equal(t, http.StatusNotFound, missing)
		assert.Equal(t, http.StatusNotFound, bad)
		assert.Equal(t, problemOf(t, fbody), problemOf(t, mbody), "чужое и несуществующее неразличимы")
		assert.Equal(t, problemOf(t, fbody), problemOf(t, bbody))
	})
	t.Run("конфликт и проверка входа", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.owner()
		e.tenants.EXPECT().InviteUser(mock.Anything, mock.Anything).
			Return(tenantport.InviteUserResponse{}, apperr.Wrap(apperr.Conflict, assert.AnError)).Once()
		status, _, body := e.do(t, http.MethodPost, path, e.idp.Token(t, user, tenant), `{"email":"x@example.test"}`)
		assert.Equal(t, http.StatusConflict, status, string(body))
		status, _, body = e.do(t, http.MethodPost, path, e.idp.Token(t, user, tenant), `{"email":"x@example.test","role":"god"}`)
		assert.Equal(t, http.StatusUnprocessableEntity, status, string(body))
		status, _, _ = e.do(t, http.MethodPost, path, e.idp.Token(t, user, tenant), `{"email":"не адрес"}`)
		assert.Equal(t, http.StatusBadRequest, status, "адрес не в формате email — тело не разбирается")
		status, _, _ = e.get(t, path+"?limit=500", e.idp.Token(t, user, tenant))
		assert.Equal(t, http.StatusBadRequest, status, "limit вне 1…200")
		status, _, _ = e.get(t, path+"?limit=", e.idp.Token(t, user, tenant))
		assert.Equal(t, http.StatusBadRequest, status, "пустое число — неверный тип, а не отсутствие")
	})
}

// Перечень — только действующие приглашения, курсор следующей страницы
// передаётся как есть.
func TestListInvitations_PendingOnly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user, id := uuid.New(), uuid.New(), uuid.New()
	e.tenants.EXPECT().ListInvitations(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.ListInvitationsRequest) (tenantport.ListInvitationsResponse, error) {
			assert.Equal(t, []tenantport.InvitationStatus{tenantport.InvitationPending}, req.Statuses)
			assert.Equal(t, tenantport.PageRequest{Cursor: "c1", Limit: 2}, req.Page)
			return tenantport.ListInvitationsResponse{
				Invitations: []tenantport.InvitationInfo{{InvitationID: id, Email: "a@example.test", Role: tenantport.RoleViewer,
					Status: tenantport.InvitationPending, ExpiresAt: time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)}},
				Page: tenantport.PageResponse{NextCursor: "c2"},
			}, nil
		}).Once()
	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/invitations?cursor=c1&limit=2", e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[{"id":"`+id.String()+`","email":"a@example.test","role":"viewer","status":"pending",
		"expiresAt":"2026-10-10T00:00:00Z"}],"nextCursor":"c2"}`, string(body))
}

// Приём приглашения: субъект, адрес и имя — из токена; пользователь с
// организацией в токене — 409 без обращения к модулю; неверный токен —
// 404 модуля.
func TestAcceptInvitation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	user, tenant := uuid.New(), uuid.New()
	token := strings.Repeat("t", 43)
	joined := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	e.tenants.EXPECT().AcceptInvitation(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.AcceptInvitationRequest) (tenantport.AcceptInvitationResponse, error) {
			assert.Equal(t, token, req.InvitationToken)
			assert.Equal(t, user.String(), req.IdpSubjectID)
			assert.NotEmpty(t, req.Email, "адрес — из утверждения email")
			return tenantport.AcceptInvitationResponse{Membership: tenantport.MembershipInfo{
				TenantID: tenant, UserID: user, Email: req.Email, Role: tenantport.RoleAdmin,
				Status: tenantport.MemberStatusActive, JoinedAt: joined,
			}}, nil
		}).Once()
	status, _, body := e.do(t, http.MethodPost, "/api/v1/invitations/"+token+"/accept", e.idp.Token(t, user, uuid.Nil), "")
	require.Equal(t, http.StatusOK, status, string(body))
	var m map[string]any
	require.NoError(t, json.Unmarshal(body, &m))
	assert.Equal(t, user.String(), m["userId"])
	assert.Equal(t, "admin", m["role"])
	assert.Equal(t, "active", m["status"])
	assert.Equal(t, "2026-10-03T09:00:00Z", m["joinedAt"])

	status, _, body = e.do(t, http.MethodPost, "/api/v1/invitations/"+token+"/accept", e.idp.Token(t, user, tenant), "")
	assert.Equal(t, http.StatusConflict, status, "участник организации второе приглашение не принимает: %s", body)

	e.tenants.EXPECT().AcceptInvitation(mock.Anything, mock.Anything).
		Return(tenantport.AcceptInvitationResponse{}, apperr.Wrap(apperr.NotFound, assert.AnError)).Once()
	status, _, _ = e.do(t, http.MethodPost, "/api/v1/invitations/"+token+"x/accept", e.idp.Token(t, uuid.New(), uuid.Nil), "")
	assert.Equal(t, http.StatusNotFound, status)

	status, _, _ = e.do(t, http.MethodPost, "/api/v1/invitations/"+token+"/accept", "", "")
	assert.Equal(t, http.StatusUnauthorized, status, "приём — только вошедшим")
}
