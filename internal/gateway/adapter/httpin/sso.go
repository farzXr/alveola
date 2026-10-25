package httpin

import (
	"context"
	"errors"

	"alveola/api"
	identityport "alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// Федерация корпоративного провайдера идентификации организации (FR-3,
// US-102; R1.8.3). Право — organization.manage_billing: настраивает
// федерацию только Owner (SA/10-role-policy.md; сверка R0.10.6, G1-68).
// Тариф и признак corporate-sso проверяет Identity & Access — владелец
// федерации, — Gateway проверяет только право.

var errNoIdentity = errors.New("httpin: модуль Identity & Access не подключён")

// GetSsoConfig — GET /organizations/{orgId}/sso.
func (s *Server) GetSsoConfig(ctx context.Context, _ api.GetSsoConfigRequestObject) (api.GetSsoConfigResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermManageBilling)
	if err != nil {
		return nil, err
	}
	if s.identity == nil {
		return nil, apperr.Wrap(apperr.Unavailable, errNoIdentity)
	}
	resp, err := s.identity.GetSsoConfig(ctx, identityport.GetSsoConfigRequest{TenantID: tc.TenantID})
	if err != nil {
		return nil, err
	}
	etag := resp.Config.ETag
	return api.GetSsoConfig200JSONResponse{Body: ssoConfig(resp.Config),
		Headers: api.GetSsoConfig200ResponseHeaders{ETag: &etag}}, nil
}

// UpdateSsoConfig — PUT /organizations/{orgId}/sso: полная замена
// настроек с обязательной версией (без If-Match — 428, устаревшая — 412).
// Секрет клиента передаётся модулю и дальше — только в Keycloak.
func (s *Server) UpdateSsoConfig(ctx context.Context, req api.UpdateSsoConfigRequestObject) (api.UpdateSsoConfigResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermManageBilling)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	if s.identity == nil {
		return nil, apperr.Wrap(apperr.Unavailable, errNoIdentity)
	}
	protocol, ok := ssoProtocolIn[req.Body.Protocol]
	if !ok {
		return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/protocol", Detail: "протокол — oidc или saml", Code: "invalid-value"})
	}
	in := identityport.SsoConfig{
		Enabled: req.Body.Enabled, Protocol: protocol, MetadataURL: req.Body.MetadataUrl,
		AllowedEmailDomains: req.Body.AllowedEmailDomains,
	}
	if req.Body.ClientId != nil {
		in.ClientID = *req.Body.ClientId
	}
	var secret string
	if req.Body.ClientSecret != nil {
		secret = *req.Body.ClientSecret
	}
	resp, err := s.identity.UpdateSsoConfig(ctx, identityport.UpdateSsoConfigRequest{
		TenantID: tc.TenantID, Config: in, ClientSecret: secret, IfMatch: req.Params.IfMatch,
	})
	if err != nil {
		return nil, err
	}
	etag := resp.Config.ETag
	return api.UpdateSsoConfig200JSONResponse{Body: ssoConfig(resp.Config),
		Headers: api.UpdateSsoConfig200ResponseHeaders{ETag: &etag}}, nil
}

var ssoProtocolIn = map[api.SsoConfigRequestProtocol]identityport.SsoProtocol{
	api.SsoConfigRequestProtocolOidc: identityport.SsoProtocolOIDC,
	api.SsoConfigRequestProtocolSaml: identityport.SsoProtocolSAML,
}

var ssoProtocolOut = map[identityport.SsoProtocol]api.SsoConfigProtocol{
	identityport.SsoProtocolOIDC: api.SsoConfigProtocolOidc,
	identityport.SsoProtocolSAML: api.SsoConfigProtocolSaml,
}

var ssoStatus = map[identityport.SsoStatus]api.SsoConfigStatus{
	identityport.SsoNotConfigured:       api.SsoConfigStatusNotConfigured,
	identityport.SsoPendingVerification: api.SsoConfigStatusPendingVerification,
	identityport.SsoActive:              api.SsoConfigStatusActive,
	identityport.SsoError:               api.SsoConfigStatusError,
}

// ssoConfig — настройки в типах контракта. Поля, которых у настроек нет
// (ненастроенная федерация, clientId у SAML), отсутствуют.
func ssoConfig(c identityport.SsoConfig) api.SsoConfig {
	out := api.SsoConfig{
		Enabled: c.Enabled, AllowedEmailDomains: c.AllowedEmailDomains, IdpAlias: c.IdpAlias, LoginUrl: c.LoginURL,
		Status: ssoStatus[c.Status], VerifiedAt: c.VerifiedAt,
	}
	if out.AllowedEmailDomains == nil {
		out.AllowedEmailDomains = []string{}
	}
	if p, ok := ssoProtocolOut[c.Protocol]; ok {
		out.Protocol = &p
	}
	if c.MetadataURL != "" {
		out.MetadataUrl = &c.MetadataURL
	}
	if c.ClientID != "" {
		out.ClientId = &c.ClientID
	}
	if c.LastError != "" {
		out.LastError = &c.LastError
	}
	return out
}
