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

	tenantport "alveola/internal/tenant/port"
)

func (e *env) post(t *testing.T, path, token, body string, headers map[string]string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, out
}

func idemKey() map[string]string { return map[string]string{"Idempotency-Key": uuid.NewString()} }

// POST /organizations (US-101): владелец — субъект токена, адрес — из
// токена, тариф — пробный; ответ — организация в pendingVerification.
func TestCreateOrganization(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	user, tenant := uuid.New(), uuid.New()
	created := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	e.tenants.EXPECT().CreateTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.CreateTenantRequest) (tenantport.CreateTenantResponse, error) {
			assert.Equal(t, tenantport.CreateTenantRequest{
				Name: "Школа № 7", Plan: tenantport.PlanTrial, OwnerEmail: user.String() + "@example.test",
				OwnerUserID: user, OwnerDisplayName: "Тестовый Пользователь",
			}, req)
			return tenantport.CreateTenantResponse{Tenant: tenantport.TenantInfo{
				TenantID: tenant, Name: req.Name, Plan: tenantport.PlanTrial,
				Status: tenantport.StatusPendingVerification, CreatedAt: created,
			}}, nil
		}).Once()
	body := `{"name":"Школа № 7","ownerEmail":"` + strings.ToUpper(user.String()) + `@EXAMPLE.TEST"}`
	status, out := e.post(t, "/api/v1/organizations", e.idp.Token(t, user, uuid.Nil), body, idemKey())
	require.Equal(t, http.StatusCreated, status, string(out))
	var got map[string]any
	require.NoError(t, json.Unmarshal(out, &got))
	assert.Equal(t, map[string]any{
		"id": tenant.String(), "name": "Школа № 7", "plan": "trial", "status": "pendingVerification",
		"createdAt": "2026-10-03T09:00:00Z",
	}, got, "trialEndsAt нет: пробный период начнётся с подтверждения адреса")
}

// Отказы: пользователь уже в организации — 409; адрес не свой и платный
// тариф — 422 с полем; без ключа идемпотентности — 400; без токена — 401.
func TestCreateOrganization_Rejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	user := uuid.New()
	noOrg := e.idp.Token(t, user, uuid.Nil)
	own := `"ownerEmail":"` + user.String() + `@example.test"`

	status, out := e.post(t, "/api/v1/organizations", e.idp.Token(t, user, uuid.New()), `{"name":"x",`+own+`}`, idemKey())
	assert.Equal(t, http.StatusConflict, status, string(out))

	status, out = e.post(t, "/api/v1/organizations", noOrg, `{"name":"x","ownerEmail":"stranger@example.test"}`, idemKey())
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Contains(t, string(out), `"pointer":"/ownerEmail"`)

	status, out = e.post(t, "/api/v1/organizations", noOrg, `{"name":"x",`+own+`,"plan":"pro"}`, idemKey())
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Contains(t, string(out), `"pointer":"/plan"`)

	status, _ = e.post(t, "/api/v1/organizations", noOrg, `{"name":"x",`+own+`}`, nil)
	assert.Equal(t, http.StatusBadRequest, status, "Idempotency-Key обязателен (контракт)")

	status, _ = e.post(t, "/api/v1/organizations", "", `{"name":"x",`+own+`}`, idemKey())
	assert.Equal(t, http.StatusUnauthorized, status)
}
