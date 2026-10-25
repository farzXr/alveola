package authn

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
)

// Realm — область Keycloak, выпустившая токен (13a-technology-stack.md,
// раздел 6.1): управляемая область пользователей организаций и отдельная
// alveola-platform для сотрудников платформы.
type Realm string

// Области.
const (
	// RealmClient — пользователи организаций-клиентов (с брокерингом
	// корпоративных IdP).
	RealmClient Realm = "client"
	// RealmPlatform — сотрудники платформы: Platform Admin, операторы
	// поддержки. Отдельная область — иначе mapper федерированного IdP
	// клиента выставил бы claim platform:support (08, раздел 1.3).
	RealmPlatform Realm = "platform"
)

// PlatformSupport — роль сотрудника поддержки (x-required-permission
// platform:support в alveola-api.yaml). Принимается только из токена
// области alveola-platform.
const PlatformSupport = "platform:support"

// Principal — субъект запроса (00-conventions.md, раздел 9), разобранный
// из проверенного токена.
type Principal struct {
	// Realm — область, выпустившая токен.
	Realm Realm
	// Subject — утверждение sub: идентификатор учётной записи Keycloak.
	Subject string
	// UserID — sub как UUID. Решение реализации: идентификатор
	// пользователя платформы совпадает с идентификатором учётной записи
	// Keycloak (sub у Keycloak — UUID, в том числе у пользователей,
	// пришедших через брокеринг).
	UserID uuid.UUID
	// Email — адрес учётной записи (утверждение email).
	Email string
	// EmailVerified — адрес подтверждён в Keycloak (email_verified). По
	// нему организация владельца выходит из ожидания подтверждения (FR-5,
	// R0.4.3); подтверждает адрес только поставщик идентичности.
	EmailVerified bool
	// Name — отображаемое имя (утверждение name).
	Name string
	// TenantID — утверждение tenant_id: единственный источник контекста
	// организации (00-conventions.md, раздел 9). uuid.Nil — пользователь
	// ещё без организации (POST /organizations,
	// authenticated-without-organization) и всегда — у сотрудников
	// платформы: из токена области alveola-platform tenant_id не читается.
	TenantID uuid.UUID
	// IdpAlias — псевдоним корпоративного провайдера, через которого
	// выполнен вход (утверждение identity_provider: заметка сессии
	// Keycloak, которую выпускает преобразователь клиента alveola-bff;
	// R1.8.3). Пусто — вход через управляемую область. Только у области
	// клиентов: в область сотрудников федерация не настраивается (T-31).
	IdpAlias string
	// PlatformRole — PlatformSupport, если роль выдана в области
	// alveola-platform; в токене области клиентов всегда пусто.
	PlatformRole string
	// ACR — уровень аутентификации (acr).
	ACR string
	// AMR — применённые методы аутентификации (amr, RFC 8176), массив.
	AMR []string
	// AuthTime — момент аутентификации (auth_time); нулевой — утверждения
	// нет.
	AuthTime time.Time
	// ExpiresAt — истечение токена (exp).
	ExpiresAt time.Time
}

// HasPlatformRole сообщает, что субъект — сотрудник платформы с ролью
// role.
func (p Principal) HasPlatformRole(role string) bool {
	return p.Realm == RealmPlatform && p.PlatformRole == role
}

// hasAllAMR сообщает, что перечень методов содержит все требуемые.
func (p Principal) hasAllAMR(required []string) bool {
	if len(required) == 0 {
		return false
	}
	for _, m := range required {
		if !slices.Contains(p.AMR, m) {
			return false
		}
	}
	return true
}

type principalKey struct{}

// WithPrincipal помещает субъекта в контекст. Вызывается middleware
// аутентификации Gateway; ключ контекста неэкспортируемый — чужой пакет
// не подменит субъекта.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// FromContext возвращает субъекта запроса; false — запрос не
// аутентифицирован.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
