//go:build integration

package authn

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/testkit"
)

// Области платформы из deploy/keycloak (R0.4.1), импортированные в
// тестовый Keycloak тем же --import-realm, что в dev и staging. Проверка
// идёт через тот же Authenticator, что в приложении: настройка области,
// без которой платформа не принимает токен (адресат, tenant_id, уровень
// второго фактора), ловится здесь, а не при первом входе в staging.

// Вход паролем в управляемую область: токен клиента alveola-bff проходит
// проверку, tenant_id берётся из атрибута учётной записи (его выставляет
// платформа через административный API, R0.4.3), второй фактор вход
// паролем не подтверждает.
func TestRealms_ClientPasswordLogin(t *testing.T) {
	t.Parallel()
	kc := testkit.Keycloak(t)
	tenant := uuid.New()
	email := "owner-" + uuid.NewString()[:8] + "@example.test"
	const password = "Пароль-владельца-1" //nolint:gosec // пароль учётной записи тестового Keycloak
	sub := kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{
		Email: email, Password: password, EmailVerified: true,
		Attributes: map[string][]string{"tenant_id": {tenant.String()}},
	})

	tok := codeFlow(t, kc, testkit.KeycloakClientRealm, testkit.KeycloakBFFClient, kc.BFFClientSecret,
		testkit.Credentials{Email: email, Password: password}, nil)

	a, err := New(config.OIDC{IssuerURL: kc.Issuer(testkit.KeycloakClientRealm), ClientID: testkit.KeycloakBFFClient})
	require.NoError(t, err)
	p, err := a.Verify(t.Context(), tok.Access)
	require.NoError(t, err)
	assert.Equal(t, RealmClient, p.Realm)
	assert.Equal(t, sub, p.Subject)
	assert.Equal(t, tenant, p.TenantID, "tenant_id — из атрибута учётной записи")
	assert.False(t, p.AuthTime.IsZero(), "auth_time в токене доступа")
	assert.Empty(t, p.PlatformRole)
	err = StaffPolicy.Check(p, time.Now())
	assert.True(t, apperr.Is(err, apperr.StepUpRequired), "пароль не подтверждает второй фактор: acr=%q amr=%v", p.ACR, p.AMR)
	// Токен области клиентов не годится консоли поддержки (T-71).
	staff, err := New(config.OIDC{
		PlatformIssuerURL: kc.Issuer(testkit.KeycloakPlatformRealm), PlatformClientID: testkit.KeycloakSupportClient,
	})
	require.NoError(t, err)
	_, err = staff.Verify(t.Context(), tok.Access)
	assert.True(t, apperr.Is(err, apperr.Unauthenticated))
}

// Вход сотрудника: пароль и одноразовый код. Уровень acr — "mfa"
// (acr.loa.map области), amr — pwd и otp, auth_time — момент входа, роль
// platform:support — из области сотрудников; политика сотрудников
// (FR-4) выполнена. Повторный запрос авторизации с max_age требует ОБА
// фактора заново и даёт новое auth_time — механизм повторного
// подтверждения (FR-2a), на который опирается R0.4.6.
func TestRealms_StaffOTPLogin(t *testing.T) {
	t.Parallel()
	kc := testkit.Keycloak(t)
	email := "staff-" + uuid.NewString()[:8] + "@example.test"
	const password = "Пароль-сотрудника-12" //nolint:gosec // пароль учётной записи тестового Keycloak
	otp := "otp-" + uuid.NewString()
	kc.Admin().CreateUser(t, testkit.KeycloakPlatformRealm, testkit.KeycloakUser{
		Email: email, Password: password, EmailVerified: true, OTPSecret: otp,
		RealmRoles: []string{PlatformSupport},
	})
	creds := testkit.Credentials{Email: email, Password: password, OTPSecret: otp}
	a, err := New(config.OIDC{
		PlatformIssuerURL: kc.Issuer(testkit.KeycloakPlatformRealm), PlatformClientID: testkit.KeycloakSupportClient,
	})
	require.NoError(t, err)

	b := testkit.NewBrowser(t)
	tok := codeFlowWith(t, kc, b, testkit.KeycloakPlatformRealm, testkit.KeycloakSupportClient, kc.SupportClientSecret, creds, nil)
	p, err := a.Verify(t.Context(), tok.Access)
	require.NoError(t, err)
	assert.Equal(t, RealmPlatform, p.Realm)
	assert.Equal(t, PlatformSupport, p.PlatformRole)
	assert.Equal(t, uuid.Nil, p.TenantID)
	assert.Equal(t, ACRMFA, p.ACR)
	assert.Subset(t, p.AMR, []string{"pwd", "otp"})
	assert.WithinDuration(t, time.Now(), p.AuthTime, time.Minute)
	require.NoError(t, StaffPolicy.Check(p, time.Now()))

	// amr — и в токене, выпущенном позже входа (обновление через секунду
	// с лишним): у ссылок методов задана давность default.reference.maxAge.
	// Без неё Keycloak считает метод истёкшим уже в следующую секунду
	// после входа, и amr зависел бы от того, успел ли обмен кода.
	time.Sleep(1100 * time.Millisecond)
	refreshed := kc.Token(t, testkit.KeycloakPlatformRealm, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {tok.Refresh},
		"client_id": {testkit.KeycloakSupportClient}, "client_secret": {kc.SupportClientSecret},
	})
	access, _ := refreshed["access_token"].(string) //nolint:errcheck // отсутствующее поле — пустая строка, Verify откажет
	pr, err := a.Verify(t.Context(), access)
	require.NoError(t, err)
	assert.Subset(t, pr.AMR, []string{"pwd", "otp"}, "amr после обновления токена")
	assert.Equal(t, ACRMFA, pr.ACR)

	// Повторное подтверждение: давность входа больше max_age — Keycloak
	// снова спрашивает пароль и код (в том же браузере, при живой сессии).
	time.Sleep(2 * time.Second)
	again := codeFlowWith(t, kc, b, testkit.KeycloakPlatformRealm, testkit.KeycloakSupportClient, kc.SupportClientSecret,
		creds, url.Values{"max_age": {"1"}})
	p2, err := a.Verify(t.Context(), again.Access)
	require.NoError(t, err)
	assert.True(t, p2.AuthTime.After(p.AuthTime), "новое auth_time: %v после %v", p2.AuthTime, p.AuthTime)
	assert.Equal(t, ACRMFA, p2.ACR)
}

// Сервисная учётная запись alveola-admin: только manage-users и
// view-users своей области (10g/04, ClientCredentials) — читает
// учётные записи, но не меняет конфигурацию области и не видит область
// сотрудников. Её письмо подтверждения адреса уходит через SMTP области
// (подстановки KC_SMTP_* при импорте).
func TestRealms_AdminServiceAccount(t *testing.T) {
	t.Parallel()
	kc := testkit.Keycloak(t)
	resp := kc.Token(t, testkit.KeycloakClientRealm, url.Values{
		"grant_type": {"client_credentials"}, "client_id": {testkit.KeycloakAdminClient},
		"client_secret": {kc.AdminClientSecret},
	})
	token, _ := resp["access_token"].(string) //nolint:errcheck // пустой токен уронит запросы ниже
	require.NotEmpty(t, token)

	testkit.KeycloakRequest(t, kc.BaseURL, token, http.MethodGet, "/admin/realms/alveola/users?max=1", nil, http.StatusOK)
	testkit.KeycloakRequest(t, kc.BaseURL, token, http.MethodPost, "/admin/realms/alveola/clients",
		map[string]any{"clientId": "rogue-" + uuid.NewString()[:8]}, http.StatusForbidden)
	testkit.KeycloakRequest(t, kc.BaseURL, token, http.MethodPut, "/admin/realms/alveola",
		map[string]any{"registrationAllowed": false}, http.StatusForbidden)
	testkit.KeycloakRequest(t, kc.BaseURL, token, http.MethodGet, "/admin/realms/alveola-platform/users", nil, http.StatusForbidden)

	email := "verify-" + uuid.NewString()[:8] + "@example.test"
	const password = "Пароль-проверки-1" //nolint:gosec // пароль учётной записи тестового Keycloak
	id := kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{Email: email, Password: password})
	testkit.KeycloakRequest(t, kc.BaseURL, token, http.MethodPut, "/admin/realms/alveola/users/"+id+"/send-verify-email", nil, http.StatusNoContent)
	msgs := kc.Mailpit.WaitFor(t, email, 1, 30*time.Second)
	assert.Contains(t, msgs[0].Subject, "Подтверждение")
}

// Политика паролей и защита от перебора управляемой области (NFR-SEC-4:
// требования к стойкости предъявляются к конфигурации IdP).
func TestRealms_PasswordPolicyAndBruteForce(t *testing.T) {
	t.Parallel()
	kc := testkit.Keycloak(t)
	resp := kc.Token(t, "master", url.Values{
		"grant_type": {"password"}, "client_id": {"admin-cli"},
		"username": {kc.AdminUser}, "password": {kc.AdminPassword},
	})
	admin, _ := resp["access_token"].(string) //nolint:errcheck // пустой токен уронит запросы ниже

	// Пароль короче 12 символов отвергается политикой области.
	shortEmail := "short-" + uuid.NewString()[:8] + "@example.test"
	short := testkit.KeycloakRequest(t, kc.BaseURL, admin, http.MethodPost, "/admin/realms/alveola/users", map[string]any{
		"username": shortEmail, "email": shortEmail, "firstName": "Тест", "lastName": "Политика", "enabled": true,
		"credentials": []map[string]any{{"type": "password", "value": "Short-1", "temporary": false}},
	}, http.StatusBadRequest)
	var body struct {
		Error string `json:"error"`
	}
	short.Decode(t, &body)
	assert.Equal(t, "invalidPasswordMinLengthMessage", body.Error)

	// Пять неверных паролей подряд — учётная запись временно заблокирована.
	// Попытки чаще раза в секунду Keycloak считает перебором сразу
	// (quickLoginCheckMilliSeconds) и блокирует, не дожидаясь пятой, поэтому
	// число учтённых неудач не проверяется — только факт блокировки.
	email := "brute-" + uuid.NewString()[:8] + "@example.test"
	const password = "Верный-пароль-12" //nolint:gosec // пароль учётной записи тестового Keycloak
	id := kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{Email: email, Password: password, EmailVerified: true})
	redirect := "http://127.0.0.1:1/cb/" + uuid.NewString()
	kc.Admin().AllowRedirect(t, testkit.KeycloakClientRealm, testkit.KeycloakBFFClient, redirect)
	_, challenge := testkit.PKCE()
	b := testkit.NewBrowser(t)
	page := b.Get(t, kc.AuthorizeURL(testkit.KeycloakClientRealm, testkit.KeycloakBFFClient, redirect, challenge, nil))
	for range 5 {
		require.Equal(t, http.StatusOK, page.StatusCode)
		action := formActionOf(t, page.Body)
		page = b.PostForm(t, action, url.Values{"username": {email}, "password": {"неверный-пароль"}})
	}
	status := testkit.KeycloakRequest(t, kc.BaseURL, admin, http.MethodGet,
		"/admin/realms/alveola/attack-detection/brute-force/users/"+id, nil, http.StatusOK)
	var bf struct {
		Disabled    bool `json:"disabled"`
		NumFailures int  `json:"numFailures"`
	}
	status.Decode(t, &bf)
	assert.True(t, bf.Disabled, "после серии неудач учётная запись заблокирована")
	assert.Positive(t, bf.NumFailures)
}

// NFR-SEC-4 (R0.10.8): «стойкость хеширования (Argon2id, при
// недоступности — bcrypt с параметром не ниже 12) предъявляется к
// конфигурации провайдера и проверяется при его приёмке». Политика обеих
// областей задаёт hashAlgorithm(argon2), и пароль новой учётной записи
// действительно хранится хешем Argon2 (вариант id) — проверяется по
// сохранённому учётному данному, а не только по тексту политики.
func TestRealms_PasswordHashArgon2(t *testing.T) {
	t.Parallel()
	kc := testkit.Keycloak(t)
	resp := kc.Token(t, "master", url.Values{
		"grant_type": {"password"}, "client_id": {"admin-cli"},
		"username": {kc.AdminUser}, "password": {kc.AdminPassword},
	})
	admin, _ := resp["access_token"].(string) //nolint:errcheck // пустой токен уронит запросы ниже

	for _, realm := range []string{testkit.KeycloakClientRealm, testkit.KeycloakPlatformRealm} {
		var rep struct {
			PasswordPolicy string `json:"passwordPolicy"`
		}
		testkit.KeycloakRequest(t, kc.BaseURL, admin, http.MethodGet, "/admin/realms/"+realm, nil, http.StatusOK).Decode(t, &rep)
		assert.Contains(t, rep.PasswordPolicy, "hashAlgorithm(argon2)", "политика паролей области %s", realm)

		email := "argon-" + uuid.NewString()[:8] + "@example.test"
		const password = "Пароль-хеширования-1234" //nolint:gosec // пароль учётной записи тестового Keycloak
		id := kc.Admin().CreateUser(t, realm, testkit.KeycloakUser{Email: email, Password: password})
		var creds []struct {
			Type           string `json:"type"`
			CredentialData string `json:"credentialData"`
		}
		testkit.KeycloakRequest(t, kc.BaseURL, admin, http.MethodGet, "/admin/realms/"+realm+"/users/"+id+"/credentials",
			nil, http.StatusOK).Decode(t, &creds)
		require.Len(t, creds, 1)
		assert.Equal(t, "password", creds[0].Type)
		var data struct {
			Algorithm            string              `json:"algorithm"`
			AdditionalParameters map[string][]string `json:"additionalParameters"`
		}
		require.NoError(t, json.Unmarshal([]byte(creds[0].CredentialData), &data), creds[0].CredentialData)
		assert.Equal(t, "argon2", data.Algorithm, "хеш пароля в области %s", realm)
		assert.Equal(t, []string{"id"}, data.AdditionalParameters["type"], "вариант Argon2id")
	}
}

// R1.8.6, требования к выпуску R1 (дорожная карта, 4.2):
//   - ссылка на политику обработки персональных данных — на страницах
//     входа и регистрации управляемой области (152-ФЗ ст. 18.1 ч. 2:
//     доступ к политике там, где собираются данные); тема alveola из
//     deploy/keycloak/themes;
//   - журналы входа и действий администраторов Keycloak хранятся 90 суток
//     (R1.8.4, перечень процессов обработки, П-6) в обеих областях.
func TestRealms_PrivacyPolicyLinkAndEventRetention(t *testing.T) {
	t.Parallel()
	kc := testkit.Keycloak(t)
	resp := kc.Token(t, "master", url.Values{
		"grant_type": {"password"}, "client_id": {"admin-cli"},
		"username": {kc.AdminUser}, "password": {kc.AdminPassword},
	})
	admin, _ := resp["access_token"].(string) //nolint:errcheck // пустой токен уронит запросы ниже

	const ninetyDays = 90 * 24 * 60 * 60
	for _, realm := range []string{testkit.KeycloakClientRealm, testkit.KeycloakPlatformRealm} {
		var rep struct {
			EventsEnabled      bool              `json:"eventsEnabled"`
			EventsExpiration   int               `json:"eventsExpiration"`
			AdminEventsEnabled bool              `json:"adminEventsEnabled"`
			Attributes         map[string]string `json:"attributes"`
			LoginTheme         string            `json:"loginTheme"`
		}
		testkit.KeycloakRequest(t, kc.BaseURL, admin, http.MethodGet, "/admin/realms/"+realm, nil, http.StatusOK).Decode(t, &rep)
		assert.True(t, rep.EventsEnabled, "журнал входа области %s", realm)
		assert.Equal(t, ninetyDays, rep.EventsExpiration, "срок журнала входа области %s", realm)
		assert.True(t, rep.AdminEventsEnabled, "журнал администраторов области %s", realm)
		assert.Equal(t, "7776000", rep.Attributes["adminEventsExpiration"], "срок журнала администраторов области %s", realm)
		if realm == testkit.KeycloakClientRealm {
			assert.Equal(t, "alveola", rep.LoginTheme)
		}
	}

	const link = `href="https://alveola.ru/privacy"`
	redirect := "http://127.0.0.1:1/cb/" + uuid.NewString()
	kc.Admin().AllowRedirect(t, testkit.KeycloakClientRealm, testkit.KeycloakBFFClient, redirect)
	_, challenge := testkit.PKCE()
	for name, extra := range map[string]url.Values{"вход": nil, "регистрация": {"prompt": {"create"}}} {
		page := testkit.NewBrowser(t).Get(t, kc.AuthorizeURL(testkit.KeycloakClientRealm, testkit.KeycloakBFFClient, redirect, challenge, extra))
		require.Equal(t, http.StatusOK, page.StatusCode, name)
		assert.Contains(t, page.Body, link, "страница «%s»: ссылка на политику", name)
		assert.Contains(t, page.Body, "Политика обработки персональных данных", name)
		assert.Contains(t, page.Body, `rel="noopener noreferrer"`, name)
	}
}

// tokens — токены ответа конечной точки токенов.
type tokens struct {
	Access  string
	Refresh string
	ID      string
}

// codeFlow — вход по коду авторизации с PKCE через страницы Keycloak в
// новом браузере.
func codeFlow(t *testing.T, kc testkit.KeycloakServer, realm, client, secret string, c testkit.Credentials, extra url.Values) tokens {
	t.Helper()
	return codeFlowWith(t, kc, testkit.NewBrowser(t), realm, client, secret, c, extra)
}

func codeFlowWith(t *testing.T, kc testkit.KeycloakServer, b *testkit.Browser, realm, client, secret string, c testkit.Credentials, extra url.Values) tokens {
	t.Helper()
	// Адрес возврата не обслуживается: браузер теста не следует
	// перенаправлению из Keycloak, код берётся из Location.
	redirect := "http://127.0.0.1:1/cb/" + uuid.NewString()
	kc.Admin().AllowRedirect(t, realm, client, redirect)
	verifier, challenge := testkit.PKCE()
	start := b.Get(t, kc.AuthorizeURL(realm, client, redirect, challenge, extra))
	back := b.Login(t, kc, start, c)
	out := kc.Exchange(t, realm, client, secret, back, redirect, verifier)
	str := func(k string) string { s, _ := out[k].(string); return s } //nolint:errcheck // отсутствующее поле — пустая строка
	return tokens{Access: str("access_token"), Refresh: str("refresh_token"), ID: str("id_token")}
}

func formActionOf(t *testing.T, body string) string {
	t.Helper()
	const marker = `action="`
	i := strings.Index(body, marker)
	require.GreaterOrEqual(t, i, 0, "форма входа")
	rest := body[i+len(marker):]
	return strings.ReplaceAll(rest[:strings.Index(rest, `"`)], "&amp;", "&")
}
