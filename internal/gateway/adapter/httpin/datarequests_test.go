package httpin_test

import (
	"net/http"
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

// US-205 (Gateway): Owner подаёт заявку на выгрузку — 202, Location и
// заявка со сроком 30 дней в состоянии pending; повторная подача
// возвращает исполняемую заявку тем же ответом.
func TestCreateDataRequest_Export(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user, id := uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	e.tenants.EXPECT().RequestDataExport(mock.Anything, tenantport.RequestDataExportRequest{TenantID: tenant, RequestedByUserID: user}).
		Return(tenantport.RequestDataExportResponse{Created: true, Request: tenantport.DataRequestInfo{RequestID: id, TenantID: tenant,
			Kind: tenantport.DataRequestExport, Status: tenantport.DataRequestPending, RequestedAt: at,
			DueAt: at.Add(30 * 24 * time.Hour), RequestedByUserID: user}}, nil).Once()
	base := "/api/v1/organizations/" + tenant.String() + "/data-requests"
	status, header, body := e.do(t, http.MethodPost, base, e.idp.Token(t, user, tenant), `{"kind":"export"}`)
	require.Equal(t, http.StatusAccepted, status, string(body))
	assert.Equal(t, base+"/"+id.String(), header.Get("Location"))
	assert.JSONEq(t, `{"id":"`+id.String()+`","kind":"export","status":"pending",
		"requestedAt":"2026-10-06T09:00:00Z","dueAt":"2026-11-05T09:00:00Z"}`, string(body))
}

// Заявку подаёт только Owner (organization.manage_billing): Admin —
// 403, порт не вызывается; читать заявки Admin может
// (organization.administer).
func TestDataRequests_Access(t *testing.T) {
	t.Parallel()
	t.Run("Admin", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.role(authz.OrgAdmin)
		tenant, user := uuid.New(), uuid.New()
		base := "/api/v1/organizations/" + tenant.String() + "/data-requests"
		token := e.idp.Token(t, user, tenant)
		status, _, body := e.do(t, http.MethodPost, base, token, `{"kind":"export"}`)
		assert.Equal(t, http.StatusForbidden, status, string(body))
		e.tenants.EXPECT().ListDataRequests(mock.Anything, tenantport.ListDataRequestsRequest{TenantID: tenant}).
			Return(tenantport.ListDataRequestsResponse{}, nil).Once()
		status, _, body = e.get(t, base, token)
		require.Equal(t, http.StatusOK, status, string(body))
		assert.JSONEq(t, `{"items":[]}`, string(body))
	})
	t.Run("Viewer", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.role(authz.OrgViewer)
		tenant, user := uuid.New(), uuid.New()
		status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/data-requests", e.idp.Token(t, user, tenant))
		assert.Equal(t, http.StatusForbidden, status, string(body))
	})
}

// Перечень и заявка: готовая выгрузка — со сроком архива; без хранилища
// архивов ссылки нет (exportUri отсутствует), прерванная — с причиной;
// чужая или несуществующая заявка и неразбираемый идентификатор — один
// ответ 404 (FR-51).
func TestListAndGetDataRequests(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user := uuid.New(), uuid.New()
	at := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	ready := tenantport.DataRequestInfo{RequestID: uuid.New(), TenantID: tenant, Kind: tenantport.DataRequestExport,
		Status: tenantport.DataRequestReady, RequestedAt: at, DueAt: at.Add(30 * 24 * time.Hour), CompletedAt: at.Add(time.Hour),
		ExportURI: "s3://exports/k.zip", ExportExpiresAt: at.Add(7 * 24 * time.Hour)}
	failed := tenantport.DataRequestInfo{RequestID: uuid.New(), TenantID: tenant, Kind: tenantport.DataRequestExport,
		Status: tenantport.DataRequestFailed, RequestedAt: at, DueAt: at.Add(30 * 24 * time.Hour), CompletedAt: at,
		FailureReason: "хранилище недоступно"}
	e.tenants.EXPECT().ListDataRequests(mock.Anything, tenantport.ListDataRequestsRequest{TenantID: tenant,
		Page: tenantport.PageRequest{Limit: 2}}).
		Return(tenantport.ListDataRequestsResponse{Requests: []tenantport.DataRequestInfo{ready, failed},
			Page: tenantport.PageResponse{NextCursor: "c2"}}, nil).Once()
	base := "/api/v1/organizations/" + tenant.String() + "/data-requests"
	token := e.idp.Token(t, user, tenant)
	status, _, body := e.get(t, base+"?limit=2", token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"nextCursor":"c2","items":[
		{"id":"`+ready.RequestID.String()+`","kind":"export","status":"ready","requestedAt":"2026-10-06T09:00:00Z",
		 "dueAt":"2026-11-05T09:00:00Z","completedAt":"2026-10-06T10:00:00Z","exportExpiresAt":"2026-10-13T09:00:00Z"},
		{"id":"`+failed.RequestID.String()+`","kind":"export","status":"failed","requestedAt":"2026-10-06T09:00:00Z",
		 "dueAt":"2026-11-05T09:00:00Z","completedAt":"2026-10-06T09:00:00Z","failureReason":"хранилище недоступно"}]}`, string(body))

	e.tenants.EXPECT().GetDataRequest(mock.Anything, tenantport.GetDataRequestRequest{RequestID: ready.RequestID, TenantID: tenant}).
		Return(tenantport.GetDataRequestResponse{Request: ready}, nil).Once()
	status, _, body = e.get(t, base+"/"+ready.RequestID.String(), token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"status":"ready"`)

	foreign := uuid.New()
	e.tenants.EXPECT().GetDataRequest(mock.Anything, tenantport.GetDataRequestRequest{RequestID: foreign, TenantID: tenant}).
		Return(tenantport.GetDataRequestResponse{}, apperr.New(apperr.NotFound, "нет")).Once()
	status, _, missing := e.get(t, base+"/"+foreign.String(), token)
	require.Equal(t, http.StatusNotFound, status)
	status, _, unparsable := e.get(t, base+"/not-a-uuid", token)
	require.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, problemOf(t, missing)["detail"], problemOf(t, unparsable)["detail"])
}

// US-205 (удаление, Gateway; FR-2a): без второго фактора — 401 с
// параметрами повторной аутентификации, порт не вызывается; со вторым
// фактором — заявка с фразой подтверждения; неверная фраза — 422
// /confirmationPhrase от порта.
func TestCreateDataRequest_Deletion(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user, id := uuid.New(), uuid.New(), uuid.New()
	base := "/api/v1/organizations/" + tenant.String() + "/data-requests"
	body := `{"kind":"deletion","confirmationPhrase":"Школа № 42"}`

	status, header, raw := e.do(t, http.MethodPost, base, e.idp.Token(t, user, tenant), body)
	require.Equal(t, http.StatusUnauthorized, status, string(raw))
	assert.Contains(t, header.Get("WWW-Authenticate"), `error="insufficient_user_authentication"`)
	assert.Contains(t, header.Get("WWW-Authenticate"), `acr_values="mfa"`)

	at := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	e.tenants.EXPECT().RequestDataDeletion(mock.Anything, tenantport.RequestDataDeletionRequest{TenantID: tenant,
		RequestedByUserID: user, ConfirmationPhrase: "Школа № 42"}).
		Return(tenantport.RequestDataDeletionResponse{Created: true, Request: tenantport.DataRequestInfo{RequestID: id,
			TenantID: tenant, Kind: tenantport.DataRequestDeletion, Status: tenantport.DataRequestPending, RequestedAt: at,
			DueAt: at.Add(30 * 24 * time.Hour)}}, nil).Once()
	status, header, raw = e.do(t, http.MethodPost, base, e.idp.MFAToken(t, user, tenant), body)
	require.Equal(t, http.StatusAccepted, status, string(raw))
	assert.Equal(t, base+"/"+id.String(), header.Get("Location"))
	assert.Contains(t, string(raw), `"kind":"deletion"`)

	e.tenants.EXPECT().RequestDataDeletion(mock.Anything, mock.Anything).Return(tenantport.RequestDataDeletionResponse{},
		apperr.InvalidInput(apperr.Violation{Pointer: "/confirmationPhrase", Detail: "введите название организации", Code: "mismatch"})).Once()
	status, _, raw = e.do(t, http.MethodPost, base, e.idp.MFAToken(t, user, tenant), `{"kind":"deletion","confirmationPhrase":"x"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, string(raw))
	assert.Contains(t, string(raw), "/confirmationPhrase")
}

// Шаги саги удаления в карточке заявки (FR-48): владелец, состояние,
// попытки, момент завершения и причина отказа.
func TestGetDataRequest_DeletionSteps(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user, id := uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	done := at.Add(time.Minute)
	e.tenants.EXPECT().GetDataRequest(mock.Anything, tenantport.GetDataRequestRequest{RequestID: id, TenantID: tenant}).
		Return(tenantport.GetDataRequestResponse{Request: tenantport.DataRequestInfo{RequestID: id, TenantID: tenant,
			Kind: tenantport.DataRequestDeletion, Status: tenantport.DataRequestInProgress, RequestedAt: at,
			DueAt: at.Add(30 * 24 * time.Hour), Steps: []tenantport.DeletionStep{
				{Owner: "devices", Status: tenantport.DeletionStepDone, Attempts: 1, CompletedAt: &done},
				{Owner: "telemetry", Status: tenantport.DeletionStepPending, Attempts: 2, FailureReason: "clickhouse недоступен"},
				{Owner: "authz", Status: tenantport.DeletionStepSkipped, Attempts: 1, CompletedAt: &done},
			}}}, nil).Once()
	status, _, raw := e.get(t, "/api/v1/organizations/"+tenant.String()+"/data-requests/"+id.String(), e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(raw))
	assert.JSONEq(t, `{"id":"`+id.String()+`","kind":"deletion","status":"inProgress","requestedAt":"2026-10-06T09:00:00Z",
		"dueAt":"2026-11-05T09:00:00Z","steps":[
		{"owner":"devices","status":"done","attempts":1,"completedAt":"2026-10-06T09:01:00Z"},
		{"owner":"telemetry","status":"pending","attempts":2,"failureReason":"clickhouse недоступен"},
		{"owner":"authz","status":"skipped","attempts":1,"completedAt":"2026-10-06T09:01:00Z"}]}`, string(raw))
}
