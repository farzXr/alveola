//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/flags"
	"alveola/internal/platform/testkit"
)

// US-102 (FR-3, R1.8.3) сквозь процесс serve с настоящими Keycloak и flagd:
// организация на тарифе Enterprise, которой признак corporate-sso включён
// правкой файла flagd, настраивает провайдера OIDC (отдельная область
// того же Keycloak); пользователь выбирает «Войти через SSO» — idpAlias, —
// проходит вход у провайдера организации и получает сессию по возвращённым
// утверждениям. Учётная запись привязана к организации провайдера
// фиксированным преобразователем: утверждение tenant_id, которое провайдер
// присылает сам (чужая организация), не действует (TC-NFR-SEC2-06, T-30).
// Прав у неё нет до принятия приглашения; приняв его, она участник с ролью
// приглашения. Адрес не из доменов организации — вход не допущен
// (sso_denied, T-27); признак выключен — вход через провайдера недоступен
// (sso_unavailable) до перенаправления.
func TestServe_US102_CorporateSSO(t *testing.T) {
	a, kc := setEnvKeycloak(t)
	fd := testkit.Flagd(t, testkit.TenantFlags(t, flags.CorporateSSO))
	t.Setenv("ALVEOLA_FLAGS__OFREP_URL", fd.OFREPURL)
	// Входы и опрос startLogin в одном тесте — больше 10 анонимных запросов
	// в минуту с одного адреса (R1.3.11): ограничение частоты здесь не
	// проверяется.
	t.Setenv("ALVEOLA_RATELIMIT__ENABLED", "false")
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, &strings.Builder{}))
	done := startRun(t, a)
	t.Cleanup(func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	})
	base := "http://" + a.public
	owner, orgID := registerOwner(t, kc, base)
	setPlan(t, a, orgID, "ENTERPRISE")
	ssoPath := "/api/v1/organizations/" + orgID + "/sso"

	// Признак выключен — функция недоступна организации (403).
	p := owner.Get(t, base+ssoPath)
	require.Equal(t, http.StatusForbidden, p.StatusCode, p.Body)
	assert.Contains(t, p.Body, "plan-feature-unavailable")

	// Включение организации правкой файла признаков — без перезапуска.
	fd.SetFlags(t, testkit.TenantFlags(t, flags.CorporateSSO, uuid.MustParse(orgID)))
	require.Eventually(t, func() bool { return owner.Get(t, base+ssoPath).StatusCode == http.StatusOK },
		30*time.Second, 300*time.Millisecond, "признак corporate-sso включён")
	p = owner.Get(t, base+ssoPath)
	etag := p.Header.Get("ETag")
	require.NotEmpty(t, etag)

	smuggled := uuid.NewString()
	corp := kc.CorporateIdP(t, map[string]string{"tenant_id": smuggled})
	saved := csrfRequestIfMatch(t, owner, base, http.MethodPut, ssoPath, etag,
		`{"enabled":true,"protocol":"oidc","metadataUrl":"`+corp.MetadataURL+`","clientId":"`+corp.ClientID+
			`","clientSecret":"`+corp.ClientSecret+`","allowedEmailDomains":["school42.test"]}`)
	require.Equal(t, http.StatusOK, saved.StatusCode, saved.Body)
	var cfg map[string]any
	require.NoError(t, json.Unmarshal([]byte(saved.Body), &cfg))
	alias := "sso-" + orgID
	assert.Equal(t, alias, cfg["idpAlias"])
	assert.Equal(t, "pendingVerification", cfg["status"])
	assert.Equal(t, base+"/login?sso="+alias, cfg["loginUrl"])
	assert.NotContains(t, saved.Body, corp.ClientSecret, "секрет клиента в ответе не возвращается")

	// «Войти через SSO»: сразу к провайдеру организации.
	email := "ivan-" + uuid.NewString()[:8] + "@school42.test"
	corp.AddUser(t, email, "Иван", "Петров")
	ivan := ssoLogin(t, kc, base, alias, email)
	require.Equal(t, http.StatusFound, ivan.StatusCode, ivan.Body)
	assert.Equal(t, base+"/", ivan.Location(), "сессия создана, возврат в приложение")
	b := ivan.browser
	m := me(t, b, base)
	assert.Equal(t, email, m["email"])
	assert.Equal(t, orgID, m["organizationId"], "организация — по псевдониму провайдера, а не из утверждения провайдера")
	assert.NotEqual(t, smuggled, m["organizationId"])
	assert.Nil(t, m["orgRole"], "прав до приглашения нет")
	assert.Equal(t, http.StatusNotFound, b.Get(t, base+"/api/v1/organizations/"+orgID+"/devices").StatusCode,
		"без роли организация вне области действия")
	p = owner.Get(t, base+ssoPath)
	assert.Contains(t, p.Body, `"status":"active"`, "первый допущенный вход подтвердил федерацию")

	// Приглашение организации — та же учётная запись входа через SSO.
	token := inviteByEmail(t, a, owner, base, orgID, email, "operator")
	accepted := csrfRequest(t, b, base, http.MethodPost, "/api/v1/invitations/"+token+"/accept", "", uuid.NewString())
	require.Equal(t, http.StatusOK, accepted.StatusCode, accepted.Body)
	require.Eventually(t, func() bool { return me(t, b, base)["orgRole"] == "operator" },
		30*time.Second, 300*time.Millisecond, "роль приглашения в сессии")
	assert.Equal(t, http.StatusOK, b.Get(t, base+"/api/v1/organizations/"+orgID+"/devices").StatusCode)

	// Адрес не из доменов организации — сессии нет (T-27).
	stranger := "petr-" + uuid.NewString()[:8] + "@gmail.test"
	corp.AddUser(t, stranger, "Пётр", "Сидоров")
	denied := ssoLogin(t, kc, base, alias, stranger)
	require.Equal(t, http.StatusFound, denied.StatusCode, denied.Body)
	assert.Equal(t, base+"/login?error=sso_denied", denied.Location())
	assert.Equal(t, http.StatusUnauthorized, denied.browser.Get(t, base+"/api/v1/me").StatusCode)

	// Признак выключен — отказ до перенаправления к провайдеру.
	fd.SetFlags(t, testkit.TenantFlags(t, flags.CorporateSSO))
	require.Eventually(t, func() bool {
		start := testkit.NewBrowser(t).Get(t, base+"/api/v1/auth/login?idpAlias="+alias)
		return start.StatusCode == http.StatusFound && start.Location() == base+"/login?error=sso_unavailable"
	}, 30*time.Second, 300*time.Millisecond, "вход через провайдера недоступен")
}

// ssoResult — ответ на возврат в BFF после входа у провайдера и браузер.
type ssoResult struct {
	testkit.Page
	browser *testkit.Browser
}

// ssoLogin — вход через провайдера организации: startLogin с idpAlias,
// страница входа области провайдера, возврат в BFF (completeLogin).
func ssoLogin(t *testing.T, kc testkit.KeycloakServer, base, alias, email string) ssoResult {
	t.Helper()
	b := testkit.NewBrowser(t)
	start := b.Get(t, base+"/api/v1/auth/login?idpAlias="+alias)
	require.Equal(t, http.StatusFound, start.StatusCode, start.Body)
	back := b.Login(t, kc, start, testkit.Credentials{Email: email, Password: testkit.CorpUserPassword})
	require.True(t, strings.HasPrefix(back.Location(), base+"/api/v1/auth/callback"), "возврат в BFF: %s", back.Location())
	return ssoResult{Page: b.Get(t, back.Location()), browser: b}
}

// csrfRequestIfMatch — изменяющий запрос веб-клиента с If-Match.
func csrfRequestIfMatch(t *testing.T, b *testkit.Browser, base, method, path, etag, body string) testkit.Page {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", base)
	req.Header.Set("Idempotency-Key", uuid.NewString())
	req.Header.Set("If-Match", etag)
	for _, c := range b.Cookies(t, base) {
		if c.Name == "__Host-csrf" {
			req.Header.Set("X-CSRF-Token", c.Value)
		}
	}
	return b.Do(t, req)
}

// setPlan — тариф организации в обход API (оплата — R3).
func setPlan(t *testing.T, a addrs, tenantID, plan string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	_, err = conn.Exec(t.Context(), `UPDATE tenants.tenants SET plan = $2 WHERE tenant_id = $1`, tenantID, plan)
	require.NoError(t, err)
}
