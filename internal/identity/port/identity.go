package port

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Identity — входящий порт модуля: alveola.identity.v1.IdentityService
// (00-conventions.md, раздел 2.2). Объявлены только реализованные
// методы; остальные RPC (профиль, приглашение, отключение, удаление)
// добавляют задачи, которые их реализуют.
//
// Пароли через порт не проходят ни в одном методе (NFR-SEC-4): учётные
// данные проверяет и хранит только провайдер идентификации.
type Identity interface {
	// ResolveSubject — профиль пользователя при входе (just-in-time,
	// 10g/03): создаётся при первом входе пользователя организации и
	// обновляется из утверждений при каждом. Пользователь без организации
	// профиля не получает — ответ строится из утверждений (Created =
	// false, профиль не сохранён).
	ResolveSubject(ctx context.Context, req ResolveSubjectRequest) (ResolveSubjectResponse, error)
	// RequestPasswordReset — восстановление доступа (FR-6, R0.4.5):
	// провайдер отправит письмо со ссылкой на смену пароля, если учётная
	// запись с адресом есть. Ответ не зависит от её существования и
	// возвращается до обращения к провайдеру; неверный формат адреса —
	// apperr.Invalid.
	RequestPasswordReset(ctx context.Context, req RequestPasswordResetRequest) (RequestPasswordResetResponse, error)
	// DeleteByTenant — удаление учётных записей у поставщика
	// идентичности и профилей организации (FR-47; R1.5.3). Идемпотентно:
	// удалённой учётной записи нет — не ошибка. Вызывает планировщик (шаг
	// саги).
	DeleteByTenant(ctx context.Context, req DeleteByTenantRequest) (DeleteByTenantResponse, error)
	// DeleteUser — уничтожение данных субъекта у поставщика идентичности
	// (FR-48a; R1.5.5): учётная запись удаляется вместе с сессиями (в ней
	// адрес и имя), профиль обезличивается — идентификатор остаётся для
	// журнала аудита. Идемпотентно. Вызывает планировщик.
	DeleteUser(ctx context.Context, req DeleteUserRequest) (DeleteUserResponse, error)
}

// DeleteByTenantRequest — alveola.identity.v1.DeleteByTenantRequest.
type DeleteByTenantRequest struct {
	TenantID      uuid.UUID
	DataRequestID uuid.UUID
}

// DeleteByTenantResponse — alveola.identity.v1.DeleteByTenantResponse.
type DeleteByTenantResponse struct {
	DeletedProfiles int32
	DeletedIdpUsers int32
}

// RequestPasswordResetRequest — alveola.identity.v1.RequestPasswordResetRequest.
type RequestPasswordResetRequest struct {
	Email string
}

// RequestPasswordResetResponse — alveola.identity.v1.RequestPasswordResetResponse.
type RequestPasswordResetResponse struct{}

// ResolveSubjectRequest — alveola.identity.v1.ResolveSubjectRequest.
type ResolveSubjectRequest struct {
	IdpSubjectID string
	Email        string
	GivenName    string
	FamilyName   string
	// IdpAlias — псевдоним федерированного провайдера; пусто — управляемая
	// область.
	IdpAlias string
	// TenantID — организация из утверждения tenant_id; uuid.Nil — нет.
	TenantID uuid.UUID
	// EmailVerified — утверждение email_verified.
	EmailVerified bool
}

// ProfileInfo — сообщение alveola.identity.v1.Profile. Поля mfa_enabled
// и last_login_at — с задачами, которые их ведут.
type ProfileInfo struct {
	UserID        uuid.UUID
	IdpSubjectID  string
	Email         string
	DisplayName   string
	EmailVerified bool
	CreatedAt     time.Time
	IdpAlias      string
}

// ResolveSubjectResponse — alveola.identity.v1.ResolveSubjectResponse.
// Роль организации (org_role) не возвращается: ею владеет Tenant
// Management (GetEffectiveScope).
type ResolveSubjectResponse struct {
	Profile ProfileInfo
	// TenantID — организация пользователя; uuid.Nil — не состоит.
	TenantID uuid.UUID
	// Created — профиль создан этим вызовом.
	Created bool
}

// DeleteUserRequest — alveola.identity.v1.DeleteUserRequest (R1.5.5).
type DeleteUserRequest struct {
	TenantID      uuid.UUID
	UserID        uuid.UUID
	DataRequestID uuid.UUID
}

// DeleteUserResponse — alveola.identity.v1.DeleteUserResponse (R1.5.5):
// Deleted — учётная запись удалена этим вызовом либо раньше.
type DeleteUserResponse struct {
	Deleted bool
}
