package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Псевдоним провайдера выводится из организации и обратно; чужие форматы
// организацией не считаются.
func TestSSOAlias(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	got, ok := TenantFromAlias(SSOAlias(id))
	require.True(t, ok)
	assert.Equal(t, id, got)
	for _, alias := range []string{"corp", "sso-", "sso-not-uuid", "SSO-" + id.String(), "sso-" + uuid.Nil.String(),
		"sso-" + id.String() + "x", "sso-{" + id.String() + "}"} {
		_, ok := TenantFromAlias(alias)
		assert.False(t, ok, alias)
	}
}

// emailDomainRule (T-27): домен адреса целиком из перечня, без поддоменов,
// без учёта регистра.
func TestSSOConfig_AllowsEmail(t *testing.T) {
	t.Parallel()
	c := SSOConfig{AllowedEmailDomains: []string{"school42.ru", "corp.example"}}
	for email, ok := range map[string]bool{
		"ivan@school42.ru": true, "Ivan@School42.RU": true, "a@corp.example": true,
		"ivan@mail.school42.ru": false, "ivan@school42.ru.evil": false, "ivan@gmail.com": false,
		"school42.ru": false, "@school42.ru": false, "ivan@": false, "": false,
	} {
		assert.Equal(t, ok, c.AllowsEmail(email), email)
	}
}

func TestSSOInput_Normalize(t *testing.T) {
	t.Parallel()
	none := NotConfigured(uuid.New())
	oidc := SSOInput{Enabled: true, Protocol: SSOProtocolOIDC, MetadataURL: " https://idp.example/.well-known/openid-configuration ",
		ClientID: " alveola ", ClientSecret: "s", AllowedEmailDomains: []string{"Corp.Example", "corp.example", " b.example "}}
	got, vs := oidc.Normalize(none, false)
	require.Empty(t, vs)
	assert.Equal(t, "https://idp.example/.well-known/openid-configuration", got.MetadataURL)
	assert.Equal(t, "alveola", got.ClientID)
	assert.Equal(t, []string{"b.example", "corp.example"}, got.AllowedEmailDomains, "нижний регистр, без повторов, по порядку")

	pointers := func(vs []Violation) []string {
		out := []string{}
		for _, v := range vs {
			out = append(out, v.Pointer)
		}
		return out
	}
	for name, tc := range map[string]struct {
		in        SSOInput
		prev      SSOConfig
		allowHTTP bool
		want      []string
	}{
		"http без dev": {SSOInput{Protocol: SSOProtocolSAML, MetadataURL: "http://idp.example/saml",
			AllowedEmailDomains: []string{"a.example"}}, none, false, []string{"/metadataUrl"}},
		"http в dev": {SSOInput{Protocol: SSOProtocolSAML, MetadataURL: "http://idp.example/saml",
			AllowedEmailDomains: []string{"a.example"}}, none, true, []string{}},
		"неизвестный протокол": {SSOInput{Protocol: "LDAP", MetadataURL: "https://idp.example",
			AllowedEmailDomains: []string{"a.example"}}, none, false, []string{"/protocol"}},
		"OIDC без клиента и секрета": {SSOInput{Protocol: SSOProtocolOIDC, MetadataURL: "https://idp.example",
			AllowedEmailDomains: []string{"a.example"}}, none, false, []string{"/clientId", "/clientSecret"}},
		"OIDC без секрета при том же клиенте": {SSOInput{Protocol: SSOProtocolOIDC, MetadataURL: "https://idp.example",
			ClientID: "c", AllowedEmailDomains: []string{"a.example"}},
			SSOConfig{Status: SSOActive, Protocol: SSOProtocolOIDC, ClientID: "c"}, false, []string{}},
		"OIDC без секрета при смене клиента": {SSOInput{Protocol: SSOProtocolOIDC, MetadataURL: "https://idp.example",
			ClientID: "d", AllowedEmailDomains: []string{"a.example"}},
			SSOConfig{Status: SSOActive, Protocol: SSOProtocolOIDC, ClientID: "c"}, false, []string{"/clientSecret"}},
		"SAML с клиентом": {SSOInput{Protocol: SSOProtocolSAML, MetadataURL: "https://idp.example", ClientID: "c",
			AllowedEmailDomains: []string{"a.example"}}, none, false, []string{"/clientId"}},
		"без доменов": {SSOInput{Protocol: SSOProtocolSAML, MetadataURL: "https://idp.example"}, none, false,
			[]string{"/allowedEmailDomains"}},
		"подстановочный домен и адрес": {SSOInput{Protocol: SSOProtocolSAML, MetadataURL: "https://idp.example",
			AllowedEmailDomains: []string{"*.a.example", "x@a.example", "localhost"}}, none, false,
			[]string{"/allowedEmailDomains", "/allowedEmailDomains", "/allowedEmailDomains"}},
	} {
		_, vs := tc.in.Normalize(tc.prev, tc.allowHTTP)
		assert.Equal(t, tc.want, pointers(vs), name)
	}
}

// Подтверждённая федерация остаётся подтверждённой при изменении доменов и
// включения, но не при смене провайдера; отказ Keycloak — ERROR с
// усечённой причиной.
func TestSSOInput_ApplyAndFailed(t *testing.T) {
	t.Parallel()
	tenant, verified := uuid.New(), time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	prev := SSOConfig{TenantID: tenant, Protocol: SSOProtocolOIDC, MetadataURL: "https://idp", ClientID: "c",
		AllowedEmailDomains: []string{"a.example"}, Enabled: true, Status: SSOActive, VerifiedAt: &verified,
		CreatedAt: verified}
	now := verified.Add(time.Hour)
	same := SSOInput{Protocol: SSOProtocolOIDC, MetadataURL: "https://idp", ClientID: "c",
		AllowedEmailDomains: []string{"b.example"}}
	c := same.Apply(prev, now)
	assert.Equal(t, SSOActive, c.Status)
	assert.Equal(t, &verified, c.VerifiedAt)
	assert.Equal(t, verified, c.CreatedAt)
	assert.Equal(t, now, c.UpdatedAt)

	moved := same
	moved.MetadataURL = "https://other"
	assert.Equal(t, SSOPendingVerification, moved.Apply(prev, now).Status)
	assert.Equal(t, now, same.Apply(NotConfigured(tenant), now).CreatedAt, "первая настройка")

	long := make([]byte, 600)
	for i := range long {
		long[i] = 'x'
	}
	f := same.Failed(prev, string(long), now)
	assert.Equal(t, SSOError, f.Status)
	assert.Len(t, f.LastError, 500)
	assert.Nil(t, f.VerifiedAt)
}

// Версия — хеш изменяемых полей; у ненастроенной федерации — своя.
func TestSSOConfig_ETag(t *testing.T) {
	t.Parallel()
	a := SSOConfig{Protocol: SSOProtocolSAML, MetadataURL: "https://idp", AllowedEmailDomains: []string{"a.example"},
		Status: SSOPendingVerification}
	b := a
	b.Status = SSOActive
	assert.Equal(t, a.ETag(), b.ETag(), "статус в версию не входит")
	b.Enabled = true
	assert.NotEqual(t, a.ETag(), b.ETag())
	assert.NotEqual(t, a.ETag(), NotConfigured(uuid.New()).ETag())
	assert.Regexp(t, `^"[0-9a-f]{24}"$`, a.ETag())
}
