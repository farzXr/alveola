package httpin_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	tenantport "alveola/internal/tenant/port"
)

// US-106 (Gateway): субъект подаёт заявку на выгрузку своих данных —
// 202, Location на свою заявку и срок 12 дней; без организации в токене
// — 404, порт не вызывается. Ролей у пользователя нет (источник ролей не
// настроен и не вызывается): права субъекта не зависят от ролей, в том
// числе у участника только с ролью площадки.
func TestExportOwnData(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, user, id := uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	e.tenants.EXPECT().RequestSubjectExport(mock.Anything, tenantport.RequestSubjectRequest{TenantID: tenant, UserID: user}).
		Return(tenantport.RequestSubjectResponse{Created: true, Request: tenantport.DataRequestInfo{RequestID: id, TenantID: tenant,
			Kind: tenantport.DataRequestExport, Status: tenantport.DataRequestPending, RequestedAt: at,
			DueAt: at.Add(12 * 24 * time.Hour), RequestedByUserID: user, SubjectUserID: user}}, nil).Once()
	status, header, body := e.do(t, http.MethodPost, "/api/v1/me/export", e.idp.Token(t, user, tenant), "")
	require.Equal(t, http.StatusAccepted, status, string(body))
	assert.Equal(t, "/api/v1/me/data-requests/"+id.String(), header.Get("Location"))
	assert.JSONEq(t, `{"id":"`+id.String()+`","kind":"export","status":"pending",
		"requestedAt":"2026-10-06T09:00:00Z","dueAt":"2026-10-18T09:00:00Z"}`, string(body))

	status, _, body = e.do(t, http.MethodPost, "/api/v1/me/export", e.idp.Token(t, user, uuid.Nil), "")
	assert.Equal(t, http.StatusNotFound, status, string(body))
}

// US-106 (Gateway): заявка на уничтожение — 202 с заявкой; единственный
// владелец — 409 с пояснением от порта (FR-50).
func TestDeleteOwnProfile(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, user, owner, id := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	e.tenants.EXPECT().RequestSubjectDeletion(mock.Anything, tenantport.RequestSubjectRequest{TenantID: tenant, UserID: user}).
		Return(tenantport.RequestSubjectResponse{Created: true, Request: tenantport.DataRequestInfo{RequestID: id, TenantID: tenant,
			Kind: tenantport.DataRequestDeletion, Status: tenantport.DataRequestPending, RequestedAt: at,
			DueAt: at.Add(30 * 24 * time.Hour), SubjectUserID: user}}, nil).Once()
	status, _, body := e.do(t, http.MethodDelete, "/api/v1/me", e.idp.Token(t, user, tenant), "")
	require.Equal(t, http.StatusAccepted, status, string(body))
	assert.JSONEq(t, `{"id":"`+id.String()+`","kind":"deletion","status":"pending",
		"requestedAt":"2026-10-06T09:00:00Z","dueAt":"2026-11-05T09:00:00Z"}`, string(body))

	e.tenants.EXPECT().RequestSubjectDeletion(mock.Anything, tenantport.RequestSubjectRequest{TenantID: tenant, UserID: owner}).
		Return(tenantport.RequestSubjectResponse{}, apperr.Explained(apperr.Conflict, errors.New("последний владелец"),
			"В организации должен остаться хотя бы один владелец")).Once()
	status, _, body = e.do(t, http.MethodDelete, "/api/v1/me", e.idp.Token(t, owner, tenant), "")
	require.Equal(t, http.StatusConflict, status, string(body))
	assert.Contains(t, problemOf(t, body)["detail"], "хотя бы один владелец")
}

// Заявку субъекта видит только он сам: своя — 200; заявка другого
// пользователя и заявка организации — 404, неотличимо от
// несуществующей; заявка субъекта по пути организации — тоже 404.
func TestGetOwnDataRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user := uuid.New(), uuid.New()
	at := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	info := func(subject uuid.UUID) tenantport.DataRequestInfo {
		return tenantport.DataRequestInfo{RequestID: uuid.New(), TenantID: tenant, Kind: tenantport.DataRequestExport,
			Status: tenantport.DataRequestInProgress, RequestedAt: at, DueAt: at.Add(12 * 24 * time.Hour), SubjectUserID: subject}
	}
	own, other, org := info(user), info(uuid.New()), info(uuid.Nil)
	for _, r := range []tenantport.DataRequestInfo{own, other, org} {
		e.tenants.EXPECT().GetDataRequest(mock.Anything, tenantport.GetDataRequestRequest{RequestID: r.RequestID, TenantID: tenant}).
			Return(tenantport.GetDataRequestResponse{Request: r}, nil)
	}
	missing := uuid.New()
	e.tenants.EXPECT().GetDataRequest(mock.Anything, tenantport.GetDataRequestRequest{RequestID: missing, TenantID: tenant}).
		Return(tenantport.GetDataRequestResponse{}, apperr.New(apperr.NotFound, "нет"))
	token := e.idp.Token(t, user, tenant)
	status, _, body := e.get(t, "/api/v1/me/data-requests/"+own.RequestID.String(), token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"status":"inProgress"`)

	_, _, none := e.get(t, "/api/v1/me/data-requests/"+missing.String(), token)
	for _, r := range []tenantport.DataRequestInfo{other, org} {
		status, _, body := e.get(t, "/api/v1/me/data-requests/"+r.RequestID.String(), token)
		require.Equal(t, http.StatusNotFound, status, string(body))
		assert.Equal(t, problemOf(t, none)["detail"], problemOf(t, body)["detail"])
	}
	status, _, body = e.get(t, "/api/v1/organizations/"+tenant.String()+"/data-requests/"+own.RequestID.String(), token)
	assert.Equal(t, http.StatusNotFound, status, "заявка субъекта по пути организации: %s", body)
}
