package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Федерация корпоративного провайдера идентификации организации (FR-3,
// US-102; C4 L4 10g/05-sso-broker-config.puml; R1.8.3).
//
// Один управляемый realm с брокерингом, а не realm на организацию
// (singleRealmRule): граница между организациями держится не изоляцией
// realm, а тремя ограничениями, каждое из которых выражено здесь типом
// или правилом:
//
//   - псевдоним провайдера выводится из организации (SSOAlias), и к нему
//     фиксированным преобразователем привязан tenant_id учётной записи —
//     провайдер организацию не присылает и прислать не может (T-30);
//   - перечень принимаемых атрибутов закрыт типом AttributeMapping:
//     почта, имя, фамилия и только они (attributeMappingRule, T-28);
//   - адрес принимается только из заявленных доменов организации
//     (AllowsEmail; emailDomainRule, T-27).

// Ошибки федерации.
var (
	// ErrSSONotConfigured — федерация организации не настраивалась.
	ErrSSONotConfigured = errors.New("identity: федерация провайдера идентификации не настроена")
	// ErrProviderRejected — Keycloak отверг регистрацию провайдера
	// (недоступные или неверные метаданные): настройки сохраняются со
	// статусом ERROR и причиной.
	ErrProviderRejected = errors.New("identity: Keycloak отверг регистрацию провайдера")
)

// SSOProtocol — протокол провайдера организации (identity.proto,
// SsoProtocol).
type SSOProtocol string

// Протоколы.
const (
	SSOProtocolOIDC SSOProtocol = "OIDC"
	SSOProtocolSAML SSOProtocol = "SAML"
)

// SSOStatus — состояние федерации (identity.proto, SsoStatus).
type SSOStatus string

// Состояния федерации.
const (
	// SSONotConfigured — строки настроек нет; в хранилище не пишется.
	SSONotConfigured SSOStatus = "NOT_CONFIGURED"
	// SSOPendingVerification — провайдер зарегистрирован, допущенного
	// входа через него ещё не было.
	SSOPendingVerification SSOStatus = "PENDING_VERIFICATION"
	// SSOActive — через провайдера выполнен допущенный вход.
	SSOActive SSOStatus = "ACTIVE"
	// SSOError — регистрация в Keycloak не удалась (LastError).
	SSOError SSOStatus = "ERROR"
)

// aliasPrefix — префикс псевдонима провайдера организации в realm.
const aliasPrefix = "sso-"

// SSOAlias — псевдоним провайдера организации в управляемом realm. Он же
// параметр idpAlias входа (startLogin) и kc_idp_hint Keycloak.
// Выводится из организации, а не выбирается администратором: по нему
// платформа при входе находит организацию без поиска поперёк
// организаций, а два провайдера одной организации невозможны.
func SSOAlias(tenantID uuid.UUID) string { return aliasPrefix + tenantID.String() }

// TenantFromAlias — организация псевдонима; false — псевдоним не
// провайдера организации (чужой формат).
func TenantFromAlias(alias string) (uuid.UUID, bool) {
	rest, ok := strings.CutPrefix(alias, aliasPrefix)
	if !ok {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(rest)
	if err != nil || id == uuid.Nil || SSOAlias(id) != alias {
		return uuid.Nil, false
	}
	return id, true
}

// AttributeMapping — атрибуты провайдера, которые переносятся в учётную
// запись (10g/05, AttributeMapping): ТРИ поля, а не произвольное
// соответствие. Добавить четвёртое (организацию, роль, уровень
// аутентификации) без правки этого типа невозможно.
type AttributeMapping struct {
	Email      string
	GivenName  string
	FamilyName string
}

// SAMLAttributes — имена атрибутов утверждения SAML: стандартные OID
// X.500 и eduPerson (mail, givenName, sn), которые выпускают ADFS,
// Keycloak и большинство корпоративных провайдеров. Контракт не
// передаёт имён атрибутов — перечень фиксирован платформой. У OIDC
// отображение не настраивается: Keycloak переносит утверждения email,
// given_name и family_name сам, а иных утверждений без преобразователей
// не переносит.
var SAMLAttributes = AttributeMapping{
	Email:      "urn:oid:0.9.2342.19200300.100.1.3",
	GivenName:  "urn:oid:2.5.4.42",
	FamilyName: "urn:oid:2.5.4.4",
}

// SSOConfig — настройки федерации организации (строка profiles.sso_configs,
// сообщение identity.proto SsoConfig без секрета клиента).
type SSOConfig struct {
	TenantID            uuid.UUID
	Protocol            SSOProtocol
	MetadataURL         string
	ClientID            string
	AllowedEmailDomains []string
	Enabled             bool
	Status              SSOStatus
	LastError           string
	VerifiedAt          *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// NotConfigured — ответ для организации без настроек.
func NotConfigured(tenantID uuid.UUID) SSOConfig {
	return SSOConfig{TenantID: tenantID, Status: SSONotConfigured, AllowedEmailDomains: []string{}}
}

// Alias — псевдоним провайдера организации.
func (c SSOConfig) Alias() string { return SSOAlias(c.TenantID) }

// ETag — версия настроек для If-Match: хеш изменяемых администратором
// полей, а не время изменения (00-conventions.md, раздел 14). У
// организации без настроек — своя постоянная версия: первое сохранение
// тоже требует If-Match из прочитанного ответа.
func (c SSOConfig) ETag() string {
	h := sha256.New()
	if c.Status == SSONotConfigured {
		h.Write([]byte("not-configured"))
	} else {
		enabled := "0"
		if c.Enabled {
			enabled = "1"
		}
		for _, part := range []string{string(c.Protocol), c.MetadataURL, c.ClientID, strings.Join(c.AllowedEmailDomains, ","), enabled} {
			h.Write([]byte(part))
			h.Write([]byte{0})
		}
	}
	return `"` + hex.EncodeToString(h.Sum(nil)[:12]) + `"`
}

// AllowsEmail — адрес из заявленного домена организации (emailDomainRule,
// T-27). Сравнивается домен целиком: поддомен заявленного домена не
// принимается — его мог бы заявить провайдер другой организации.
func (c SSOConfig) AllowsEmail(email string) bool {
	at := strings.LastIndexByte(email, '@')
	if at <= 0 || at == len(email)-1 {
		return false
	}
	return slices.Contains(c.AllowedEmailDomains, strings.ToLower(email[at+1:]))
}

// SSOInput — изменение настроек (10g/05, SSOInput). Секрет клиента —
// строкой только на пути в Keycloak: в SSOConfig его нет.
type SSOInput struct {
	Enabled             bool
	Protocol            SSOProtocol
	MetadataURL         string
	ClientID            string
	ClientSecret        string
	AllowedEmailDomains []string
}

// Violation — нарушение валидации поля входа (адаптер отображает в
// apperr.Violation).
type Violation struct {
	Pointer string
	Detail  string
	Code    string
}

// domainPattern — имя домена ASCII в нижнем регистре, не короче двух
// меток (punycode допустим). Подстановочные домены не принимаются.
var domainPattern = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:[a-z]{2,63}|xn--[a-z0-9-]{1,59})$`)

// maxDomains — доменов в перечне не больше (ограничение
// sso_configs_domains_check).
const maxDomains = 20

// Normalize приводит вход к хранимому виду (домены — в нижнем регистре,
// без повторов и пробелов; адрес — без пробелов) и проверяет его. prev —
// текущие настройки (Status NOT_CONFIGURED — их нет): секрет клиента OIDC
// обязателен при первой настройке OIDC и при смене идентификатора клиента
// или протокола, иначе пустой секрет оставляет прежний. allowHTTP —
// метаданные по http:// (только dev и тесты): по открытому каналу
// подменяются ключи провайдера, а с ними — любой вход.
func (in SSOInput) Normalize(prev SSOConfig, allowHTTP bool) (SSOInput, []Violation) {
	var vs []Violation
	out := in
	out.MetadataURL = strings.TrimSpace(in.MetadataURL)
	out.ClientID = strings.TrimSpace(in.ClientID)
	switch in.Protocol {
	case SSOProtocolOIDC, SSOProtocolSAML:
	default:
		vs = append(vs, Violation{"/protocol", "протокол — oidc или saml", "invalid-value"})
	}
	if u, err := url.Parse(out.MetadataURL); out.MetadataURL == "" || err != nil || u.Host == "" ||
		(u.Scheme != "https" && (u.Scheme != "http" || !allowHTTP)) {
		vs = append(vs, Violation{"/metadataUrl", "адрес метаданных провайдера — абсолютный https://", "invalid-format"})
	}
	if in.Protocol == SSOProtocolOIDC {
		if out.ClientID == "" || len(out.ClientID) > 255 {
			vs = append(vs, Violation{"/clientId", "идентификатор клиента OIDC обязателен (до 255 символов)", "required"})
		}
		rotated := prev.Status == SSONotConfigured || prev.Protocol != SSOProtocolOIDC || prev.ClientID != out.ClientID
		if in.ClientSecret == "" && rotated {
			vs = append(vs, Violation{"/clientSecret", "секрет клиента OIDC обязателен при первой настройке и смене клиента", "required"})
		}
		if len(in.ClientSecret) > 1024 {
			vs = append(vs, Violation{"/clientSecret", "секрет клиента длиннее 1024 символов", "too-long"})
		}
	} else if out.ClientID != "" || in.ClientSecret != "" {
		vs = append(vs, Violation{"/clientId", "у провайдера SAML нет клиента OIDC", "invalid-value"})
	}
	out.AllowedEmailDomains = nil
	for _, d := range in.AllowedEmailDomains {
		d = strings.ToLower(strings.TrimSpace(d))
		if !domainPattern.MatchString(d) || len(d) > 253 {
			vs = append(vs, Violation{"/allowedEmailDomains", "домен «" + d + "» — не имя домена (без *, @ и пробелов)", "invalid-format"})
			continue
		}
		if !slices.Contains(out.AllowedEmailDomains, d) {
			out.AllowedEmailDomains = append(out.AllowedEmailDomains, d)
		}
	}
	if len(out.AllowedEmailDomains) == 0 && len(vs) == 0 {
		vs = append(vs, Violation{"/allowedEmailDomains", "нужен хотя бы один домен адресов", "required"})
	}
	if len(out.AllowedEmailDomains) > maxDomains {
		vs = append(vs, Violation{"/allowedEmailDomains", "доменов не больше 20", "too-many"})
	}
	slices.Sort(out.AllowedEmailDomains)
	return out, vs
}

// Apply — новые настройки после успешной регистрации провайдера.
// Подтверждённая федерация (ACTIVE) остаётся подтверждённой, если
// провайдер тот же (протокол, метаданные, клиент), иначе — снова
// PENDING_VERIFICATION до первого допущенного входа.
func (in SSOInput) Apply(prev SSOConfig, now time.Time) SSOConfig {
	c := SSOConfig{
		TenantID: prev.TenantID, Protocol: in.Protocol, MetadataURL: in.MetadataURL, ClientID: in.ClientID,
		AllowedEmailDomains: in.AllowedEmailDomains, Enabled: in.Enabled, Status: SSOPendingVerification,
		CreatedAt: prev.CreatedAt, UpdatedAt: now,
	}
	if prev.Status == SSONotConfigured {
		c.CreatedAt = now
	}
	if prev.Status == SSOActive && prev.Protocol == in.Protocol && prev.MetadataURL == in.MetadataURL &&
		prev.ClientID == in.ClientID {
		c.Status, c.VerifiedAt = SSOActive, prev.VerifiedAt
	}
	return c
}

// Failed — настройки, регистрация которых в Keycloak не удалась: статус
// ERROR с причиной (без секретов). Вход через провайдера в этом статусе
// не допускается (CheckFederatedLogin), даже если он включён.
func (in SSOInput) Failed(prev SSOConfig, reason string, now time.Time) SSOConfig {
	c := in.Apply(prev, now)
	c.Status, c.LastError, c.VerifiedAt = SSOError, reason, nil
	if len(c.LastError) > 500 {
		c.LastError = c.LastError[:500]
	}
	return c
}

// IdentityProvider — регистрация провайдера организации в управляемом
// realm (BrokerAdmin).
type IdentityProvider struct {
	Alias       string
	TenantID    uuid.UUID
	Protocol    SSOProtocol
	MetadataURL string
	ClientID    string
	// ClientSecret — пусто: прежний секрет в Keycloak сохраняется.
	ClientSecret string
	Enabled      bool
}

// Provider — регистрация провайдера организации tenantID в realm.
func (in SSOInput) Provider(tenantID uuid.UUID) IdentityProvider {
	return IdentityProvider{
		Alias: SSOAlias(tenantID), TenantID: tenantID, Protocol: in.Protocol, MetadataURL: in.MetadataURL,
		ClientID: in.ClientID, ClientSecret: in.ClientSecret, Enabled: in.Enabled,
	}
}
