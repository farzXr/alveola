package idp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"

	"alveola/internal/identity/app/erasure"
	"alveola/internal/identity/app/onboarding"
	"alveola/internal/identity/app/sso"
	"alveola/internal/identity/domain"
	"alveola/internal/platform/apperr"
)

// Брокеринг корпоративных провайдеров организаций (C4 L4 10g/05,
// BrokerAdmin; R1.8.3). Сервисной учётной записи alveola-admin для этого
// нужны роли view-identity-providers и manage-identity-providers области
// (deploy/keycloak) — не realm-admin: ими нельзя ни ослабить политику
// паролей, ни изменить потоки входа.

var (
	_ sso.BrokerAdmin  = (*KeycloakAdmin)(nil)
	_ erasure.Accounts = (*KeycloakAdmin)(nil)
)

// Имена преобразователей провайдера организации. Перечень закрыт:
// преобразователь с другим именем, добавленный в консоли Keycloak,
// удаляется при каждой регистрации (attributeMappingRule).
const (
	mapperTenant     = "tenant-id"
	mapperEmail      = "email"
	mapperGivenName  = "first-name"
	mapperFamilyName = "last-name"
)

// maskedSecret — значение, которым Keycloak отдаёт секрет клиента
// провайдера и которое при изменении означает «секрет прежний».
const maskedSecret = "**********"

// identityProvider — IdentityProviderRepresentation в объёме, который
// пишет платформа.
type identityProvider struct {
	Alias                     string            `json:"alias"`
	DisplayName               string            `json:"displayName"`
	ProviderID                string            `json:"providerId"`
	Enabled                   bool              `json:"enabled"`
	TrustEmail                bool              `json:"trustEmail"`
	StoreToken                bool              `json:"storeToken"`
	LinkOnly                  bool              `json:"linkOnly"`
	HideOnLogin               bool              `json:"hideOnLogin"`
	FirstBrokerLoginFlowAlias string            `json:"firstBrokerLoginFlowAlias"`
	Config                    map[string]string `json:"config"`
}

// mapper — IdentityProviderMapperRepresentation.
type mapper struct {
	ID                    string            `json:"id,omitempty"`
	Name                  string            `json:"name"`
	IdentityProviderAlias string            `json:"identityProviderAlias"`
	IdentityProviderMap   string            `json:"identityProviderMapper"`
	Config                map[string]string `json:"config"`
}

// UpsertIdentityProvider — sso.BrokerAdmin. Конфигурация провайдера
// берётся из его метаданных средствами самого Keycloak (import-config:
// адреса, ключи подписи, издатель), поверх неё — параметры платформы:
//
//   - trustEmail — адрес от провайдера считается подтверждённым: домен
//     адреса проверяет платформа (CheckFederatedLogin), а провайдер
//     организации отвечает за адреса своего домена;
//   - вход «первого брокера» — поток по умолчанию first broker login, без
//     автоматического связывания с существующей учётной записью по адресу
//     (13a, раздел 6.1; T-27);
//   - hideOnLogin — кнопки провайдера на странице входа Keycloak нет:
//     провайдера выбирает kc_idp_hint из idpAlias, и чужой организации её
//     провайдер не показывается;
//   - syncMode FORCE — почта и имя обновляются из провайдера при каждом
//     входе, а tenant_id фиксированного преобразователя восстанавливается.
func (k *KeycloakAdmin) UpsertIdentityProvider(ctx context.Context, p domain.IdentityProvider) error {
	providerID := map[domain.SSOProtocol]string{domain.SSOProtocolOIDC: "oidc", domain.SSOProtocolSAML: "saml"}[p.Protocol]
	if providerID == "" {
		return fmt.Errorf("%w: неизвестный протокол %q", domain.ErrProviderRejected, p.Protocol)
	}
	cfg, err := k.importConfig(ctx, providerID, p.MetadataURL)
	if err != nil {
		return err
	}
	cfg["syncMode"] = "FORCE"
	cfg["validateSignature"] = "true"
	if p.Protocol == domain.SSOProtocolOIDC {
		secret := p.ClientSecret
		if secret == "" {
			secret = maskedSecret
		}
		maps.Copy(cfg, map[string]string{
			"clientId": p.ClientID, "clientSecret": secret, "clientAuthMethod": "client_secret_post",
			"defaultScope": "openid email profile", "pkceEnabled": "true", "pkceMethod": "S256", "useJwksUrl": "true",
		})
	}
	rep := identityProvider{
		Alias: p.Alias, DisplayName: "Корпоративный вход", ProviderID: providerID, Enabled: p.Enabled,
		TrustEmail: true, HideOnLogin: true, FirstBrokerLoginFlowAlias: "first broker login", Config: cfg,
	}
	path := "/identity-provider/instances/" + url.PathEscape(p.Alias)
	err = k.call(ctx, http.MethodGet, path, nil, http.StatusOK, &identityProvider{})
	switch {
	case err == nil:
		err = k.call(ctx, http.MethodPut, path, rep, http.StatusNoContent, nil)
	case errors.Is(err, domain.ErrAccountNotFound):
		if p.ClientSecret == "" && p.Protocol == domain.SSOProtocolOIDC {
			return fmt.Errorf("%w: провайдера нет в Keycloak, нужен секрет клиента", domain.ErrProviderRejected)
		}
		err = k.call(ctx, http.MethodPost, "/identity-provider/instances", rep, http.StatusCreated, nil)
	}
	if err != nil {
		return rejected(err)
	}
	return k.syncMappers(ctx, p)
}

// importConfig — конфигурация провайдера из его метаданных. Keycloak
// отвечает 500 на любой отказ получения или разбора метаданных — это
// отказ настроек, а не недоступность Keycloak; 502–504 и сеть —
// недоступность.
func (k *KeycloakAdmin) importConfig(ctx context.Context, providerID, metadataURL string) (map[string]string, error) {
	token, err := k.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]string{"providerId": providerID, "fromUrl": metadataURL})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		k.base+"/admin/realms/"+url.PathEscape(k.realm)+"/identity-provider/import-config", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := k.http.Do(req)
	if err != nil {
		return nil, apperr.Wrap(apperr.Unavailable, fmt.Errorf("idp: метаданные провайдера: %w", err))
	}
	defer resp.Body.Close() //nolint:errcheck // ошибка закрытия тела ответа значения не имеет
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, apperr.Wrap(apperr.Unavailable, fmt.Errorf("idp: метаданные провайдера: %w", err))
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return nil, apperr.Wrap(apperr.Unavailable, fmt.Errorf("idp: метаданные провайдера: HTTP %d", resp.StatusCode))
	default:
		return nil, fmt.Errorf("%w: метаданные по адресу %s не получены или не разобраны (HTTP %d)",
			domain.ErrProviderRejected, metadataURL, resp.StatusCode)
	}
	cfg := map[string]string{}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("%w: ответ разбора метаданных не разбирается", domain.ErrProviderRejected)
	}
	return cfg, nil
}

// rejected — отказ Keycloak в регистрации (4xx с errorMessage): ошибка
// настроек провайдера с текстом Keycloak. Недоступность — как есть.
func rejected(err error) error {
	if apperr.KindOf(err) == apperr.Unavailable {
		return err
	}
	msg := err.Error()
	var body struct {
		ErrorMessage string `json:"errorMessage"`
	}
	if i := bytes.IndexByte([]byte(msg), '{'); i >= 0 && json.Unmarshal([]byte(msg[i:]), &body) == nil && body.ErrorMessage != "" {
		msg = body.ErrorMessage
	}
	return fmt.Errorf("%w: %s", domain.ErrProviderRejected, msg)
}

// desiredMappers — закрытый перечень преобразователей провайдера:
// tenant_id — фиксированным значением организации (T-30), у SAML — почта,
// имя и фамилия из атрибутов domain.SAMLAttributes. У OIDC утверждения
// email, given_name и family_name Keycloak переносит сам.
func desiredMappers(p domain.IdentityProvider) []mapper {
	out := []mapper{{
		Name: mapperTenant, IdentityProviderAlias: p.Alias, IdentityProviderMap: "hardcoded-attribute-idp-mapper",
		Config: map[string]string{"attribute": onboarding.AttributeTenantID, "attribute.value": p.TenantID.String(), "syncMode": "FORCE"},
	}}
	if p.Protocol == domain.SSOProtocolSAML {
		for _, m := range []struct{ name, attr, user string }{
			{mapperEmail, domain.SAMLAttributes.Email, "email"},
			{mapperGivenName, domain.SAMLAttributes.GivenName, "firstName"},
			{mapperFamilyName, domain.SAMLAttributes.FamilyName, "lastName"},
		} {
			out = append(out, mapper{
				Name: m.name, IdentityProviderAlias: p.Alias, IdentityProviderMap: "saml-user-attribute-idp-mapper",
				Config: map[string]string{"attribute.name": m.attr, "user.attribute": m.user, "syncMode": "FORCE"},
			})
		}
	}
	return out
}

// syncMappers приводит преобразователи провайдера к закрытому перечню:
// лишние удаляются, отличающиеся заменяются, недостающие создаются.
func (k *KeycloakAdmin) syncMappers(ctx context.Context, p domain.IdentityProvider) error {
	base := "/identity-provider/instances/" + url.PathEscape(p.Alias) + "/mappers"
	var current []mapper
	if err := k.call(ctx, http.MethodGet, base, nil, http.StatusOK, &current); err != nil {
		return err
	}
	want := desiredMappers(p)
	for _, c := range current {
		i := slices.IndexFunc(want, func(w mapper) bool {
			return w.Name == c.Name && w.IdentityProviderMap == c.IdentityProviderMap && maps.Equal(w.Config, c.Config)
		})
		if i >= 0 {
			want = slices.Delete(want, i, i+1)
			continue
		}
		if err := k.call(ctx, http.MethodDelete, base+"/"+url.PathEscape(c.ID), nil, http.StatusNoContent, nil); err != nil &&
			!errors.Is(err, domain.ErrAccountNotFound) {
			return err
		}
	}
	for _, w := range want {
		if err := k.call(ctx, http.MethodPost, base, w, http.StatusCreated, nil); err != nil {
			return err
		}
	}
	return nil
}

// DeleteIdentityProvider — sso.BrokerAdmin, erasure.Accounts.
func (k *KeycloakAdmin) DeleteIdentityProvider(ctx context.Context, alias string) error {
	err := k.call(ctx, http.MethodDelete, "/identity-provider/instances/"+url.PathEscape(alias), nil, http.StatusNoContent, nil)
	if errors.Is(err, domain.ErrAccountNotFound) {
		return nil
	}
	return err
}
