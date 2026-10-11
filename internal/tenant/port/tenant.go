package port

import (
	"context"
	"time"

	"github.com/google/uuid"

	"alveola/internal/tenant/domain"
)

// Tenant — входящий порт модуля: alveola.tenant.v1.TenantService
// (00-conventions.md, раздел 2.2). На R0–R1 его реализует
// internal/tenant/app.Service внутри процесса, на R2 — gRPC-клиент того
// же сервиса; вызывающий код разницы не видит.
//
// Объявлены только реализованные методы. Остальные RPC сервиса
// (квоты, участники, площадки, подписка) добавляются задачами, которые
// их реализуют: метод, отвечающий «не реализовано», был бы ловушкой для
// вызывающего, а не частью контракта.
type Tenant interface {
	// CreateTenant создаёт организацию. С владельцем (OwnerUserID) —
	// регистрация пользователем (createOrganization, FR-1, R0.4.3):
	// пробный тариф, PENDING_VERIFICATION до подтверждения адреса
	// владельца; без владельца — служебная команда alveola tenant create.
	// Пользователь, уже состоящий в организации, — apperr.Conflict.
	CreateTenant(ctx context.Context, req CreateTenantRequest) (CreateTenantResponse, error)
	// ConfirmOwnerEmail переводит организацию из PENDING_VERIFICATION в
	// TRIAL, когда адрес владельца подтверждён (FR-5). Не владелец —
	// apperr.Forbidden; организация в другом статусе не меняется.
	ConfirmOwnerEmail(ctx context.Context, req ConfirmOwnerEmailRequest) (ConfirmOwnerEmailResponse, error)
	// GetEffectiveScope — роль пользователя в организации и площадки с
	// ролями. ТОЛЬКО ДЛЯ ОТОБРАЖЕНИЯ (GET /me): решение о доступе
	// принимает platform/authz (tenant.proto).
	GetEffectiveScope(ctx context.Context, req GetEffectiveScopeRequest) (GetEffectiveScopeResponse, error)
	// GetTenant возвращает организацию. Чужая и несуществующая
	// организация неразличимы: apperr.NotFound (FR-51).
	GetTenant(ctx context.Context, req GetTenantRequest) (GetTenantResponse, error)
	// GetPlanLimits возвращает ЭФФЕКТИВНЫЕ пределы тарифа организации —
	// с учётом неистёкшего индивидуального расширения (решение Р-11).
	GetPlanLimits(ctx context.Context, req GetPlanLimitsRequest) (GetPlanLimitsResponse, error)
}

// Перечисления контракта. Объявлены в domain (00-conventions.md,
// раздел 6) и доступны через порт псевдонимами: другие модули
// импортируют только port.
type (
	Plan    = domain.Plan
	Status  = domain.Status
	Channel = domain.Channel
	OrgRole = domain.OrgRole
)

// Значения перечислений.
const (
	PlanTrial      = domain.PlanTrial
	PlanBasic      = domain.PlanBasic
	PlanPro        = domain.PlanPro
	PlanEnterprise = domain.PlanEnterprise

	StatusPendingVerification = domain.StatusPendingVerification
	StatusTrial               = domain.StatusTrial
	StatusActive              = domain.StatusActive
	StatusPendingPayment      = domain.StatusPendingPayment
	StatusSuspendedNonpayment = domain.StatusSuspendedNonpayment
	StatusBlockedAdmin        = domain.StatusBlockedAdmin
	StatusPendingDeletion     = domain.StatusPendingDeletion

	ChannelEmail = domain.ChannelEmail
	ChannelPush  = domain.ChannelPush
	ChannelSMS   = domain.ChannelSMS

	RoleOwner    = domain.RoleOwner
	RoleAdmin    = domain.RoleAdmin
	RoleOperator = domain.RoleOperator
	RoleViewer   = domain.RoleViewer
)

// TenantInfo — сообщение alveola.tenant.v1.Tenant. Индивидуальное
// расширение лимитов (custom_limit_override) наружу не отдаётся до
// задачи, которая его устанавливает (SetCustomLimitOverride): действующие
// пределы с его учётом возвращает GetPlanLimits.
type TenantInfo struct {
	TenantID uuid.UUID
	Name     string
	Plan     Plan
	Status   Status
	// CreatedAt — момент создания.
	CreatedAt time.Time
	// TrialEndsAt — окончание пробного периода; нулевое — не задано.
	TrialEndsAt time.Time
	// DeletionScheduledAt — плановое удаление данных; нулевое — нет.
	DeletionScheduledAt time.Time
}

// CreateTenantRequest — alveola.tenant.v1.CreateTenantRequest. Поле
// idempotency_key не перенесено: повтор регистрации отсекает
// идемпотентность Gateway (ключ Idempotency-Key), а повтор после неё —
// ключ users.user_id (пользователь уже в организации).
type CreateTenantRequest struct {
	Name string
	// Plan — тариф; пустой — PLAN_TRIAL (умолчание контракта). При
	// регистрации (OwnerUserID задан) допустим только PLAN_TRIAL.
	Plan Plan
	// OwnerEmail — адрес владельца (регистрация).
	OwnerEmail string
	// OwnerUserID — владелец: субъект токена регистрации; uuid.Nil —
	// служебное создание без владельца.
	OwnerUserID uuid.UUID
	// OwnerDisplayName — отображаемое имя владельца.
	OwnerDisplayName string
}

// CreateTenantResponse — alveola.tenant.v1.CreateTenantResponse.
type CreateTenantResponse struct {
	Tenant TenantInfo
}

// GetTenantRequest — alveola.tenant.v1.GetTenantRequest.
type GetTenantRequest struct {
	TenantID uuid.UUID
}

// GetTenantResponse — alveola.tenant.v1.GetTenantResponse.
type GetTenantResponse struct {
	Tenant TenantInfo
}

// ConfirmOwnerEmailRequest — alveola.tenant.v1.ConfirmOwnerEmailRequest.
type ConfirmOwnerEmailRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
}

// ConfirmOwnerEmailResponse — alveola.tenant.v1.ConfirmOwnerEmailResponse.
type ConfirmOwnerEmailResponse struct {
	Tenant TenantInfo
	// Confirmed — переход в TRIAL выполнен этим вызовом.
	Confirmed bool
}

// GetEffectiveScopeRequest — alveola.tenant.v1.GetEffectiveScopeRequest.
type GetEffectiveScopeRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
}

// EffectiveScope — alveola.tenant.v1.EffectiveScope. Роли площадок
// (site_grants) появятся вместе с площадками (R1.3).
type EffectiveScope struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	// OrgRole — роль уровня организации; пустая — не участник.
	OrgRole OrgRole
	// OrgWide — область действия — организация целиком (роль уровня
	// организации).
	OrgWide bool
}

// GetEffectiveScopeResponse — alveola.tenant.v1.GetEffectiveScopeResponse.
type GetEffectiveScopeResponse struct {
	Scope EffectiveScope
}

// GetPlanLimitsRequest — alveola.tenant.v1.GetPlanLimitsRequest.
type GetPlanLimitsRequest struct {
	TenantID uuid.UUID
}

// GetPlanLimitsResponse — alveola.tenant.v1.GetPlanLimitsResponse.
type GetPlanLimitsResponse struct {
	Plan                 Plan
	DeviceLimit          int32
	RulesPerDeviceLimit  int32
	UserLimit            int32
	SiteLimit            int32
	HistoryRetentionDays int32
	AvailableChannels    []Channel
	SMSQuotaPerMonth     int32
	// LimitsOverridden — действует индивидуальное расширение.
	LimitsOverridden bool
	// OverrideExpiresAt — срок действующего расширения; нулевое — нет.
	OverrideExpiresAt time.Time
}
