//go:build integration

package main

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// setEnvKeycloak — setEnv с настоящим Keycloak (области deploy/keycloak)
// вместо поставщика идентичности testkit: вход через BFF, регистрация и
// административный API (R0.4.2, R0.4.3).
func setEnvKeycloak(t *testing.T) (addrs, testkit.KeycloakServer) {
	t.Helper()
	a := setEnv(t)
	kc := testkit.Keycloak(t)
	base := "http://" + a.public
	redirect := base + "/api/v1/auth/callback"
	kc.Admin().AllowRedirect(t, testkit.KeycloakClientRealm, testkit.KeycloakBFFClient, redirect)
	// Возврат из письма подтверждения адреса — на вход веб-клиента.
	kc.Admin().AllowRedirect(t, testkit.KeycloakClientRealm, testkit.KeycloakBFFClient, base+"/api/v1/auth/login")
	t.Setenv("ALVEOLA_HTTP__PUBLIC_BASE_URL", base)
	t.Setenv("ALVEOLA_OIDC__ISSUER_URL", kc.Issuer(testkit.KeycloakClientRealm))
	t.Setenv("ALVEOLA_OIDC__CLIENT_ID", testkit.KeycloakBFFClient)
	t.Setenv("ALVEOLA_OIDC__CLIENT_SECRET", kc.BFFClientSecret)
	t.Setenv("ALVEOLA_OIDC__REDIRECT_URL", redirect)
	t.Setenv("ALVEOLA_OIDC__PLATFORM_ISSUER_URL", kc.Issuer(testkit.KeycloakPlatformRealm))
	t.Setenv("ALVEOLA_OIDC__PLATFORM_CLIENT_ID", testkit.KeycloakSupportClient)
	t.Setenv("ALVEOLA_KEYCLOAK_ADMIN__BASE_URL", kc.BaseURL)
	t.Setenv("ALVEOLA_KEYCLOAK_ADMIN__CLIENT_SECRET", kc.AdminClientSecret)
	return a, kc
}

// csrfRequest — изменяющий запрос браузера веб-клиента: Origin и
// X-CSRF-Token из куки, Idempotency-Key — как у клиента R0.9.1.
func csrfRequest(t *testing.T, b *testkit.Browser, base, method, path, body, key string) testkit.Page {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", base)
	req.Header.Set("Idempotency-Key", key)
	for _, c := range b.Cookies(t, base) {
		if c.Name == "__Host-csrf" {
			req.Header.Set("X-CSRF-Token", c.Value)
		}
	}
	return b.Do(t, req)
}

func me(t *testing.T, b *testkit.Browser, base string) map[string]any {
	t.Helper()
	p := b.Get(t, base+"/api/v1/me")
	require.Equal(t, http.StatusOK, p.StatusCode, p.Body)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(p.Body), &out))
	return out
}

var actionLink = regexp.MustCompile(`(http://\S+/login-actions/action-token\?\S+)`)

// US-101: гость регистрируется (учётная запись — в Keycloak, пароль на
// его странице), входит через BFF и регистрирует организацию; организация
// создаётся в pending_verification, письмо подтверждения уходит на его
// адрес. Подтверждение адреса по ссылке переводит организацию в пробный
// период (FR-5), токен сессии получает организацию, профиль пользователя
// создаётся, владелец читает данные организации (authz по роли OWNER).
// Повтор регистрации с тем же Idempotency-Key отдаёт исходный ответ.
func TestServe_US101_Registration(t *testing.T) {
	a, kc := setEnvKeycloak(t)
	base := "http://" + a.public
	// Таблицы ClickHouse — для чтения показаний владельцем (шаг 6).
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, &strings.Builder{}))
	done := startRun(t, a)
	defer func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	}()
	pgConn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, pgConn.Close(context.Background())) }()

	// 1. Самостоятельная регистрация учётной записи на странице Keycloak и
	// вход через BFF: сессия есть, организации нет.
	email := "owner-" + uuid.NewString()[:8] + "@example.test"
	const password = "Пароль-владельца-123" //nolint:gosec // пароль учётной записи тестового Keycloak
	b := testkit.NewBrowser(t)
	start := b.Get(t, base+"/api/v1/auth/login")
	require.Equal(t, http.StatusFound, start.StatusCode, start.Body)
	back := b.Register(t, kc, start, testkit.Credentials{Email: email, Password: password, FirstName: "Анна", LastName: "Смирнова"})
	cb := b.Get(t, back.Location())
	require.Equal(t, http.StatusFound, cb.StatusCode, cb.Body)
	user := me(t, b, base)
	assert.Equal(t, email, user["email"])
	assert.Equal(t, false, user["emailVerified"])
	assert.NotContains(t, user, "organizationId", "организации ещё нет")

	// 2. Регистрация организации: 201, pendingVerification; повтор с тем же
	// ключом — тот же ответ, вторая организация не создаётся.
	key := uuid.NewString()
	body := `{"name":"Гимназия № 1","ownerEmail":"` + email + `"}`
	created := csrfRequest(t, b, base, http.MethodPost, "/api/v1/organizations", body, key)
	require.Equal(t, http.StatusCreated, created.StatusCode, created.Body)
	var org map[string]any
	require.NoError(t, json.Unmarshal([]byte(created.Body), &org))
	assert.Equal(t, "pendingVerification", org["status"])
	assert.Equal(t, "trial", org["plan"])
	assert.NotContains(t, org, "trialEndsAt")
	orgID, _ := org["id"].(string) //nolint:errcheck // пустой идентификатор уронит проверки ниже
	replay := csrfRequest(t, b, base, http.MethodPost, "/api/v1/organizations", body, key)
	assert.Equal(t, http.StatusCreated, replay.StatusCode)
	assert.Equal(t, created.Body, replay.Body)
	assert.Equal(t, "true", replay.Header.Get("Idempotent-Replayed"))
	var tenants int
	require.NoError(t, pgConn.QueryRow(t.Context(), `SELECT count(*) FROM tenants.tenants`).Scan(&tenants))
	assert.Equal(t, 1, tenants)
	var status string
	require.NoError(t, pgConn.QueryRow(t.Context(), `SELECT status FROM tenants.tenants WHERE tenant_id = $1`, orgID).Scan(&status))
	assert.Equal(t, "PENDING_VERIFICATION", status)

	// 3. Письмо подтверждения — от Keycloak по событию регистрации, и
	// учётная запись привязана к организации: токен сессии (обновляется
	// при GET /me, пока организации нет) несёт её.
	msgs := kc.Mailpit.WaitFor(t, email, 1, 30*time.Second)
	assert.Contains(t, msgs[0].Subject, "Подтверждение")
	require.Eventually(t, func() bool { return me(t, b, base)["organizationId"] == orgID },
		30*time.Second, 300*time.Millisecond, "организация в сессии")
	user = me(t, b, base)
	assert.Equal(t, "Гимназия № 1", user["organizationName"])
	assert.Equal(t, "owner", user["orgRole"])
	var profiles int
	require.NoError(t, pgConn.QueryRow(t.Context(),
		`SELECT count(*) FROM profiles.profiles WHERE tenant_id = $1 AND email_ciphertext IS NOT NULL AND NOT email_verified`,
		orgID).Scan(&profiles))
	assert.Equal(t, 1, profiles, "профиль создан при появлении организации в токене (just-in-time)")

	// 4. Подтверждение адреса по ссылке из письма: Keycloak показывает
	// страницу подтверждения, переход по ней подтверждает адрес.
	text, err := kc.Mailpit.Text(t.Context(), msgs[0].ID)
	require.NoError(t, err)
	link := actionLink.FindString(text)
	require.NotEmpty(t, link, "ссылка в письме")
	mailBrowser := testkit.NewBrowser(t)
	page := mailBrowser.Get(t, link)
	if confirm := regexp.MustCompile(`href="([^"]*action-token[^"]*)"`).FindStringSubmatch(page.Body); confirm != nil {
		page = mailBrowser.Get(t, html.UnescapeString(confirm[1]))
	}
	require.Equal(t, http.StatusFound, page.StatusCode, "после подтверждения — перенаправление")
	userID, _ := user["userId"].(string) //nolint:errcheck // пустой идентификатор уронит запрос ниже
	assert.Equal(t, true, kc.Admin().User(t, testkit.KeycloakClientRealm, userID)["emailVerified"], "адрес подтверждён в Keycloak")

	// 5. Следующий GET /me обновляет токен (адрес не был подтверждён):
	// email_verified = true — организация переходит в пробный период на 14
	// дней от подтверждения, профиль отражает подтверждение.
	before := time.Now()
	require.Eventually(t, func() bool { return me(t, b, base)["emailVerified"] == true }, 15*time.Second, 300*time.Millisecond)
	var trialEnds time.Time
	require.NoError(t, pgConn.QueryRow(t.Context(),
		`SELECT status, trial_ends_at FROM tenants.tenants WHERE tenant_id = $1`, orgID).Scan(&status, &trialEnds))
	assert.Equal(t, "TRIAL", status)
	assert.WithinDuration(t, before.Add(14*24*time.Hour), trialEnds, time.Minute)
	require.NoError(t, pgConn.QueryRow(t.Context(),
		`SELECT count(*) FROM profiles.profiles WHERE tenant_id = $1 AND email_verified`, orgID).Scan(&profiles))
	assert.Equal(t, 1, profiles)

	// 6. Владелец читает данные своей организации: право organization.view
	// — по роли OWNER из tenants.users.
	latest := b.Get(t, base+"/api/v1/organizations/"+orgID+"/telemetry/latest")
	assert.Equal(t, http.StatusOK, latest.StatusCode, latest.Body)
	assert.JSONEq(t, `{"items":[]}`, latest.Body)

	// 7. Мобильное приложение (R2.7.2): тот же пользователь входит
	// публичным клиентом alveola-mobile — код с PKCE на адрес схемы
	// приложения, обмен без секрета. Токен доступа в заголовке
	// Authorization проходит проверку сервера (адресат alveola-bff —
	// преобразователь клиента, организация — tenant_id): /me и показания
	// читаются без куки и CSRF; токен обновления меняется без секрета.
	// Запрос авторизации без PKCE Keycloak отвергает.
	app := testkit.NewBrowser(t)
	verifier, challenge := testkit.PKCE()
	appLogin := app.Get(t, kc.AuthorizeURL(testkit.KeycloakClientRealm, mobileClient, mobileRedirect, challenge,
		url.Values{"scope": {"openid profile email"}}))
	appBack := app.Login(t, kc, appLogin, testkit.Credentials{Email: email, Password: password})
	require.True(t, strings.HasPrefix(appBack.Location(), mobileRedirect+"?"), "возврат в приложение: %s", appBack.Location())
	appTokens := kc.Exchange(t, testkit.KeycloakClientRealm, mobileClient, "", appBack, mobileRedirect, verifier)
	access, _ := appTokens["access_token"].(string)   //nolint:errcheck // пустой токен уронит запрос ниже
	refresh, _ := appTokens["refresh_token"].(string) //nolint:errcheck // то же
	appMe := bearerGet(t, base+"/api/v1/me", access)
	require.Equal(t, http.StatusOK, appMe.StatusCode, appMe.Body)
	assert.Contains(t, appMe.Body, `"organizationId":"`+orgID+`"`)
	appLatest := bearerGet(t, base+"/api/v1/organizations/"+orgID+"/telemetry/latest", access)
	assert.Equal(t, http.StatusOK, appLatest.StatusCode, appLatest.Body)
	renewed := kc.Token(t, testkit.KeycloakClientRealm, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {mobileClient},
	})
	access, _ = renewed["access_token"].(string) //nolint:errcheck // пустой токен уронит запрос ниже
	assert.Equal(t, http.StatusOK, bearerGet(t, base+"/api/v1/me", access).StatusCode)
	noPKCE := app.Get(t, kc.AuthorizeURL(testkit.KeycloakClientRealm, mobileClient, mobileRedirect, "",
		url.Values{"code_challenge_method": {""}}))
	assert.Contains(t, noPKCE.Location(), "error=invalid_request", "без PKCE — отказ")
}

// Публичный клиент мобильного приложения и его адрес возврата
// (deploy/keycloak/alveola-realm.json, apps/mobile/src/auth/oidc.ts).
const (
	mobileClient   = "alveola-mobile"
	mobileRedirect = "ru.alveola.mobile:/oauth2redirect"
)

// bearerGet — запрос мобильного приложения: токен в заголовке, без куки.
func bearerGet(t *testing.T, rawURL, token string) testkit.Page {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, http.NoBody)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	return testkit.NewBrowser(t).Do(t, req)
}
