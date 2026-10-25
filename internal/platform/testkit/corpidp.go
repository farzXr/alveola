package testkit

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// KeycloakInternalURL — адрес тестового Keycloak изнутри его контейнера.
// Метаданные корпоративного провайдера (CorporateIdP) Keycloak управляемой
// области читает сам, по этому адресу: адрес на хосте из контейнера
// недоступен. Чтобы издатель токенов провайдера совпадал с издателем из
// метаданных, у области провайдера внешний адрес закреплён этим же
// (атрибут frontendUrl), а браузер теста (Browser.Do) отправляет запросы
// на внутренний адрес на адрес хоста (BaseURL). С настоящим провайдером
// организации адрес один для всех — это особенность стенда, а не кода.
const KeycloakInternalURL = "http://localhost:8080"

// CorpUserPassword — пароль учётных записей корпоративного провайдера.
// #nosec G101 -- пароль учётной записи тестового Keycloak
const CorpUserPassword = "Корпоративный-пароль-123"

// CorporateIdP — корпоративный провайдер идентификации организации в
// тестах федерации (R1.8.3): отдельная область того же Keycloak с
// конфиденциальным клиентом OIDC платформы и клиентом SAML.
type CorporateIdP struct {
	Realm        string
	ClientID     string
	ClientSecret string
	// MetadataURL — документ обнаружения OIDC области по внутреннему адресу.
	MetadataURL string
	// SAMLMetadataURL — метаданные SAML области (IdP) по внутреннему адресу.
	SAMLMetadataURL string
	kc              KeycloakServer
}

// CorporateIdP создаёт область провайдера организации. claims —
// утверждения, которые провайдер добавляет в токены своего клиента
// фиксированным значением: так тест изображает провайдера, который
// пытается выставить, например, tenant_id чужой организации (T-30,
// TC-NFR-SEC2-06).
func (kc KeycloakServer) CorporateIdP(t testing.TB, claims map[string]string) CorporateIdP {
	t.Helper()
	c := CorporateIdP{
		Realm: "corp-" + uuid.NewString()[:8], ClientID: "alveola-broker",
		ClientSecret: "corp-secret-" + uuid.NewString()[:8], kc: kc,
	}
	c.MetadataURL = KeycloakInternalURL + "/realms/" + c.Realm + "/.well-known/openid-configuration"
	c.SAMLMetadataURL = KeycloakInternalURL + "/realms/" + c.Realm + "/protocol/saml/descriptor"
	mappers := make([]map[string]any, 0, len(claims))
	for name, value := range claims {
		mappers = append(mappers, map[string]any{
			"name": "hardcoded-" + name, "protocol": "openid-connect", "protocolMapper": "oidc-hardcoded-claim-mapper",
			"config": map[string]string{
				"claim.name": name, "claim.value": value, "jsonType.label": "String",
				"id.token.claim": "true", "access.token.claim": "true", "userinfo.token.claim": "true",
			},
		})
	}
	a := kc.Admin()
	// Область провайдера: без требования TLS (стенд по http) и без
	// обязательных действий.
	a.do(t, http.MethodPost, "/admin/realms", map[string]any{
		"realm": c.Realm, "enabled": true, "sslRequired": "none",
		"attributes": map[string]string{"frontendUrl": KeycloakInternalURL},
		"clients": []map[string]any{{
			"clientId": c.ClientID, "enabled": true, "protocol": "openid-connect", "publicClient": false,
			"secret": c.ClientSecret, "standardFlowEnabled": true, "redirectUris": []string{"*"},
			"protocolMappers": mappers,
		}},
	}, http.StatusCreated)
	return c
}

// AddUser — учётная запись провайдера с подтверждённым адресом и паролем
// CorpUserPassword.
func (c CorporateIdP) AddUser(t testing.TB, email, first, last string) {
	t.Helper()
	c.kc.Admin().CreateUser(t, c.Realm, KeycloakUser{
		Email: email, FirstName: first, LastName: last, Password: CorpUserPassword, EmailVerified: true,
	})
}

// toBaseURL — адрес loc на хосте, если он внутренний адрес Keycloak.
func (kc KeycloakServer) toBaseURL(loc string) string {
	if rest, ok := strings.CutPrefix(loc, KeycloakInternalURL+"/"); ok {
		return kc.BaseURL + "/" + rest
	}
	return loc
}
