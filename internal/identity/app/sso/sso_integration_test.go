//go:build integration

package sso_test

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/identity/adapter/idp"
	"alveola/internal/identity/adapter/repo"
	"alveola/internal/identity/app/sso"
	"alveola/internal/identity/domain"
	"alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/flags"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// tenants — тарифы организаций теста (sso.Tenants).
type tenants struct {
	mu    sync.Mutex
	plans map[uuid.UUID]tenantport.Plan
}

func (f *tenants) GetTenant(_ context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	plan, ok := f.plans[req.TenantID]
	if !ok {
		return tenantport.GetTenantResponse{}, apperr.New(apperr.NotFound, "нет организации")
	}
	return tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{TenantID: req.TenantID, Plan: plan}}, nil
}

type env struct {
	m       *sso.Manager
	pool    *pg.Pool
	kc      testkit.KeycloakServer
	tenants *tenants
	clock   *clock.Fake
}

// newEnv — Manager с настоящими PostgreSQL, Keycloak (область alveola из
// deploy/keycloak, сервисная учётная запись alveola-admin) и flagd, в
// котором признак corporate-sso включён организациям enabled.
func newEnv(t *testing.T, enabled ...uuid.UUID) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	kc := testkit.Keycloak(t)
	admin, err := idp.New(config.KeycloakAdmin{BaseURL: kc.BaseURL, Realm: testkit.KeycloakClientRealm,
		ClientID: testkit.KeycloakAdminClient, ClientSecret: config.Secret(kc.AdminClientSecret)}, nil)
	require.NoError(t, err)
	fd := testkit.Flagd(t, testkit.TenantFlags(t, flags.CorporateSSO, enabled...))
	features, err := flags.New(t.Context(), fd.Config())
	require.NoError(t, err)
	e := &env{pool: pool, kc: kc, tenants: &tenants{plans: map[uuid.UUID]tenantport.Plan{}},
		clock: clock.NewFake(time.Now().UTC().Truncate(time.Second))}
	e.m = sso.New(sso.Deps{
		Pool: pool, Repo: repo.NewSSORepo(), Broker: admin, Flags: features, Tenants: e.tenants, Clock: e.clock,
		Logger: slog.New(slog.DiscardHandler), PublicBaseURL: "https://app.alveola.test", AllowHTTPMetadata: true,
	})
	return e
}

// enterprise — организация на тарифе Enterprise.
func (e *env) enterprise(tenant uuid.UUID) {
	e.tenants.mu.Lock()
	defer e.tenants.mu.Unlock()
	e.tenants.plans[tenant] = tenantport.PlanEnterprise
}

// provider — представление провайдера в области alveola (админ master).
func (e *env) provider(t *testing.T, alias string) map[string]any {
	t.Helper()
	var out map[string]any
	e.kc.Admin().Request(t, http.MethodGet, "/admin/realms/alveola/identity-provider/instances/"+alias, nil, http.StatusOK).Decode(t, &out)
	return out
}

// mappers — преобразователи провайдера: имя → (тип, настройки).
func (e *env) mappers(t *testing.T, alias string) map[string]map[string]any {
	t.Helper()
	var list []map[string]any
	e.kc.Admin().Request(t, http.MethodGet, "/admin/realms/alveola/identity-provider/instances/"+alias+"/mappers", nil, http.StatusOK).
		Decode(t, &list)
	out := map[string]map[string]any{}
	for _, m := range list {
		name, _ := m["name"].(string) //nolint:errcheck // имя есть у каждого преобразователя
		out[name] = m
	}
	return out
}

func (e *env) get(t *testing.T, tenant uuid.UUID) port.SsoConfig {
	t.Helper()
	resp, err := e.m.GetSsoConfig(t.Context(), port.GetSsoConfigRequest{TenantID: tenant})
	require.NoError(t, err)
	return resp.Config
}

func oidcInput(corp testkit.CorporateIdP, domains ...string) port.SsoConfig {
	return port.SsoConfig{Enabled: true, Protocol: port.SsoProtocolOIDC, MetadataURL: corp.MetadataURL,
		ClientID: corp.ClientID, AllowedEmailDomains: domains}
}

// FR-3 (R1.8.3): владелец Enterprise с включённым признаком регистрирует
// провайдера OIDC — в области alveola появляется провайдер с псевдонимом
// организации, скрытый со страницы входа, без связывания по адресу и с
// ЕДИНСТВЕННЫМ преобразователем: фиксированный tenant_id организации
// (T-30). Преобразователь, добавленный в консоли Keycloak, удаляется
// при следующем изменении (закрытый перечень, T-28); изменение без
// секрета сохраняет прежний секрет; версия обязательна и сверяется.
func TestUpdateSsoConfig_OIDC(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	e := newEnv(t, tenant)
	e.enterprise(tenant)
	corp := e.kc.CorporateIdP(t, nil)
	alias := "sso-" + tenant.String()

	initial := e.get(t, tenant)
	assert.Equal(t, port.SsoNotConfigured, initial.Status)
	assert.Equal(t, alias, initial.IdpAlias)
	assert.Equal(t, "https://app.alveola.test/login?sso="+alias, initial.LoginURL)
	assert.Empty(t, initial.AllowedEmailDomains)

	_, err := e.m.UpdateSsoConfig(t.Context(), port.UpdateSsoConfigRequest{TenantID: tenant,
		Config: oidcInput(corp, "School42.ru"), ClientSecret: corp.ClientSecret})
	assert.True(t, apperr.Is(err, apperr.PreconditionRequired), "без If-Match — 428: %v", err)
	_, err = e.m.UpdateSsoConfig(t.Context(), port.UpdateSsoConfigRequest{TenantID: tenant,
		Config: oidcInput(corp, "school42.ru"), ClientSecret: corp.ClientSecret, IfMatch: `"stale"`})
	assert.True(t, apperr.Is(err, apperr.PreconditionFailed), "устаревшая версия — 412: %v", err)

	saved, err := e.m.UpdateSsoConfig(t.Context(), port.UpdateSsoConfigRequest{TenantID: tenant,
		Config: oidcInput(corp, "School42.ru"), ClientSecret: corp.ClientSecret, IfMatch: initial.ETag})
	require.NoError(t, err)
	assert.Equal(t, port.SsoPendingVerification, saved.Config.Status)
	assert.Equal(t, []string{"school42.ru"}, saved.Config.AllowedEmailDomains, "домены — в нижнем регистре")
	assert.NotEqual(t, initial.ETag, saved.Config.ETag)
	assert.Equal(t, saved.Config, e.get(t, tenant), "чтение — те же настройки")

	p := e.provider(t, alias)
	assert.Equal(t, "oidc", p["providerId"])
	assert.Equal(t, true, p["enabled"])
	assert.Equal(t, true, p["hideOnLogin"], "провайдера нет на странице входа Keycloak")
	assert.Equal(t, true, p["trustEmail"])
	assert.Equal(t, "first broker login", p["firstBrokerLoginFlowAlias"], "без автоматического связывания по адресу")
	cfg, _ := p["config"].(map[string]any) //nolint:errcheck // проверяется ниже
	assert.Equal(t, corp.ClientID, cfg["clientId"])
	assert.Equal(t, "FORCE", cfg["syncMode"])
	assert.Equal(t, testkit.KeycloakInternalURL+"/realms/"+corp.Realm, cfg["issuer"], "издатель — из метаданных")
	mappers := e.mappers(t, alias)
	require.Len(t, mappers, 1, "единственный преобразователь — фиксированный tenant_id")
	assert.Equal(t, "hardcoded-attribute-idp-mapper", mappers["tenant-id"]["identityProviderMapper"])
	assert.Equal(t, map[string]any{"attribute": "tenant_id", "attribute.value": tenant.String(), "syncMode": "FORCE"},
		mappers["tenant-id"]["config"])

	// Преобразователь из консоли Keycloak: атрибут провайдера → tenant_id.
	e.kc.Admin().Request(t, http.MethodPost, "/admin/realms/alveola/identity-provider/instances/"+alias+"/mappers",
		map[string]any{"name": "smuggled", "identityProviderAlias": alias, "identityProviderMapper": "oidc-user-attribute-idp-mapper",
			"config": map[string]string{"claim": "org", "user.attribute": "tenant_id", "syncMode": "FORCE"}}, http.StatusCreated)
	off := oidcInput(corp, "school42.ru")
	off.Enabled = false
	changed, err := e.m.UpdateSsoConfig(t.Context(), port.UpdateSsoConfigRequest{TenantID: tenant, Config: off,
		IfMatch: saved.Config.ETag})
	require.NoError(t, err, "изменение без секрета — прежний секрет")
	assert.False(t, changed.Config.Enabled)
	assert.Equal(t, port.SsoPendingVerification, changed.Config.Status)
	assert.Equal(t, false, e.provider(t, alias)["enabled"], "выключенный провайдер выключен и в Keycloak")
	assert.Equal(t, []string{"tenant-id"}, keys(e.mappers(t, alias)), "посторонний преобразователь удалён")

	// Смена клиента без нового секрета — нарушение валидации.
	other := oidcInput(corp, "school42.ru")
	other.ClientID = "other-client"
	_, err = e.m.UpdateSsoConfig(t.Context(), port.UpdateSsoConfigRequest{TenantID: tenant, Config: other,
		IfMatch: changed.Config.ETag})
	assert.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
}

func keys(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// SAML: метаданные IdP — провайдер saml с подписью ответа и закрытым
// перечнем атрибутов (почта, имя, фамилия по OID X.500) и tenant_id.
func TestUpdateSsoConfig_SAML(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	e := newEnv(t, tenant)
	e.enterprise(tenant)
	corp := e.kc.CorporateIdP(t, nil)
	alias := "sso-" + tenant.String()

	saved, err := e.m.UpdateSsoConfig(t.Context(), port.UpdateSsoConfigRequest{TenantID: tenant, IfMatch: e.get(t, tenant).ETag,
		Config: port.SsoConfig{Enabled: true, Protocol: port.SsoProtocolSAML, MetadataURL: corp.SAMLMetadataURL,
			AllowedEmailDomains: []string{"corp.example"}}})
	require.NoError(t, err)
	assert.Equal(t, port.SsoPendingVerification, saved.Config.Status)
	assert.Empty(t, saved.Config.ClientID)

	p := e.provider(t, alias)
	assert.Equal(t, "saml", p["providerId"])
	cfg, _ := p["config"].(map[string]any) //nolint:errcheck // проверяется ниже
	assert.Equal(t, "true", cfg["validateSignature"])
	assert.NotEmpty(t, cfg["signingCertificate"], "ключ подписи — из метаданных")
	mappers := e.mappers(t, alias)
	require.Len(t, mappers, 4)
	for name, attr := range map[string]string{
		"email": "urn:oid:0.9.2342.19200300.100.1.3", "first-name": "urn:oid:2.5.4.42", "last-name": "urn:oid:2.5.4.4",
	} {
		assert.Equal(t, "saml-user-attribute-idp-mapper", mappers[name]["identityProviderMapper"], name)
		mc, _ := mappers[name]["config"].(map[string]any) //nolint:errcheck // проверяется ниже
		assert.Equal(t, attr, mc["attribute.name"], name)
	}
}

// Keycloak не смог получить метаданные — настройки сохранены со статусом
// ERROR и причиной (200), вход через провайдера не допускается;
// исправленные настройки регистрируются.
func TestUpdateSsoConfig_RejectedByKeycloak(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	e := newEnv(t, tenant)
	e.enterprise(tenant)
	corp := e.kc.CorporateIdP(t, nil)

	bad := oidcInput(corp, "corp.example")
	bad.MetadataURL = testkit.KeycloakInternalURL + "/realms/no-such-realm/.well-known/openid-configuration"
	saved, err := e.m.UpdateSsoConfig(t.Context(), port.UpdateSsoConfigRequest{TenantID: tenant, Config: bad,
		ClientSecret: corp.ClientSecret, IfMatch: e.get(t, tenant).ETag})
	require.NoError(t, err)
	assert.Equal(t, port.SsoError, saved.Config.Status)
	assert.Contains(t, saved.Config.LastError, "метаданные")
	assert.NotContains(t, saved.Config.LastError, corp.ClientSecret)

	_, err = e.m.CheckFederatedLogin(t.Context(), port.CheckFederatedLoginRequest{IdpAlias: saved.Config.IdpAlias})
	assert.True(t, apperr.Is(err, apperr.Forbidden), "провайдер в ошибке — вход не допускается")

	fixed, err := e.m.UpdateSsoConfig(t.Context(), port.UpdateSsoConfigRequest{TenantID: tenant,
		Config: oidcInput(corp, "corp.example"), ClientSecret: corp.ClientSecret, IfMatch: saved.Config.ETag})
	require.NoError(t, err)
	assert.Equal(t, port.SsoPendingVerification, fixed.Config.Status)
	assert.Empty(t, fixed.Config.LastError)
}

// Порядок проверок 10g/05: тариф (только Enterprise), затем признак
// corporate-sso организации; оба — 403 plan-feature-unavailable, отказ
// службы признаков — 503. Признак другой организации не помогает.
func TestSso_PlanAndFlag(t *testing.T) {
	t.Parallel()
	flagged, unflagged := uuid.New(), uuid.New()
	e := newEnv(t, flagged)

	e.tenants.plans[flagged] = tenantport.PlanPro
	_, err := e.m.GetSsoConfig(t.Context(), port.GetSsoConfigRequest{TenantID: flagged})
	assert.True(t, apperr.Is(err, apperr.PlanFeatureUnavailable), "тариф Pro: %v", err)

	e.enterprise(unflagged)
	_, err = e.m.GetSsoConfig(t.Context(), port.GetSsoConfigRequest{TenantID: unflagged})
	assert.True(t, apperr.Is(err, apperr.PlanFeatureUnavailable), "признак выключен: %v", err)
	_, err = e.m.UpdateSsoConfig(t.Context(), port.UpdateSsoConfigRequest{TenantID: unflagged, IfMatch: `"x"`,
		Config: port.SsoConfig{Protocol: port.SsoProtocolSAML, MetadataURL: "https://idp.example/saml", AllowedEmailDomains: []string{"example.com"}}})
	assert.True(t, apperr.Is(err, apperr.PlanFeatureUnavailable), "признак выключен: %v", err)

	e.enterprise(flagged)
	_, err = e.m.GetSsoConfig(t.Context(), port.GetSsoConfigRequest{TenantID: flagged})
	require.NoError(t, err)

	down, err := flags.New(t.Context(), config.Flags{OFREPURL: "http://127.0.0.1:1", Timeout: time.Second})
	require.NoError(t, err)
	m := sso.New(sso.Deps{Pool: e.pool, Repo: repo.NewSSORepo(), Flags: down, Tenants: e.tenants, Clock: e.clock,
		Logger: slog.New(slog.DiscardHandler)})
	_, err = m.GetSsoConfig(t.Context(), port.GetSsoConfigRequest{TenantID: flagged})
	assert.True(t, apperr.Is(err, apperr.Unavailable), "flagd недоступен: %v", err)
	_, err = m.CheckFederatedLogin(t.Context(), port.CheckFederatedLoginRequest{IdpAlias: "sso-" + flagged.String()})
	assert.True(t, apperr.Is(err, apperr.Unavailable), "отказ службы — 503, а не допуск и не отказ: %v", err)
}

// Допуск входа (CheckFederatedLogin): до перенаправления — признак, тариф и
// включённый провайдер; после возврата — ещё организация учётной записи и
// домен адреса (без поддоменов). Первый допущенный вход подтверждает
// федерацию (ACTIVE), отказ — нет.
func TestCheckFederatedLogin(t *testing.T) {
	t.Parallel()
	tenant, foreign := uuid.New(), uuid.New()
	e := newEnv(t, tenant)
	e.enterprise(tenant)
	alias := "sso-" + tenant.String()
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		now := e.clock.Now()
		return repo.NewSSORepo().Save(t.Context(), tx, ssoRow(tenant, true, now))
	}))

	for name, tc := range map[string]struct {
		req  port.CheckFederatedLoginRequest
		want apperr.Kind
	}{
		"неизвестный формат псевдонима": {port.CheckFederatedLoginRequest{IdpAlias: "corp"}, apperr.Forbidden},
		"организации нет":               {port.CheckFederatedLoginRequest{IdpAlias: "sso-" + foreign.String()}, apperr.Forbidden},
		"до перенаправления":            {port.CheckFederatedLoginRequest{IdpAlias: alias}, apperr.Internal},
		"учётная запись другой организации": {port.CheckFederatedLoginRequest{IdpAlias: alias, Completed: true,
			TenantID: foreign, Email: "ivan@school42.ru"}, apperr.Forbidden},
		"без организации в токене": {port.CheckFederatedLoginRequest{IdpAlias: alias, Completed: true,
			Email: "ivan@school42.ru"}, apperr.Forbidden},
		"адрес чужого домена": {port.CheckFederatedLoginRequest{IdpAlias: alias, Completed: true,
			TenantID: tenant, Email: "ivan@gmail.com"}, apperr.Forbidden},
		"поддомен заявленного домена": {port.CheckFederatedLoginRequest{IdpAlias: alias, Completed: true,
			TenantID: tenant, Email: "ivan@mail.school42.ru"}, apperr.Forbidden},
	} {
		_, err := e.m.CheckFederatedLogin(t.Context(), tc.req)
		if tc.want == apperr.Internal {
			assert.NoError(t, err, name)
			continue
		}
		assert.True(t, apperr.Is(err, tc.want), "%s: %v", name, err)
	}
	assert.Equal(t, port.SsoPendingVerification, e.get(t, tenant).Status, "отказы федерацию не подтверждают")

	resp, err := e.m.CheckFederatedLogin(t.Context(), port.CheckFederatedLoginRequest{IdpAlias: alias, Completed: true,
		TenantID: tenant, Email: "Ivan@School42.RU"})
	require.NoError(t, err)
	assert.Equal(t, tenant, resp.TenantID)
	got := e.get(t, tenant)
	assert.Equal(t, port.SsoActive, got.Status)
	require.NotNil(t, got.VerifiedAt)

	// Выключенный провайдер — отказ и до перенаправления.
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return repo.NewSSORepo().Save(t.Context(), tx, ssoRow(tenant, false, e.clock.Now()))
	}))
	_, err = e.m.CheckFederatedLogin(t.Context(), port.CheckFederatedLoginRequest{IdpAlias: alias})
	assert.True(t, apperr.Is(err, apperr.Forbidden))
}

// ssoRow — подтверждаемая федерация OIDC организации с доменом school42.ru.
func ssoRow(tenant uuid.UUID, enabled bool, now time.Time) domain.SSOConfig {
	return domain.SSOConfig{TenantID: tenant, Protocol: domain.SSOProtocolOIDC,
		MetadataURL: "https://idp.school42.ru/.well-known/openid-configuration", ClientID: "alveola",
		AllowedEmailDomains: []string{"school42.ru"}, Enabled: enabled, Status: domain.SSOPendingVerification,
		CreatedAt: now, UpdatedAt: now}
}
