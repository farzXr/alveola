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
	// CreateTenant создаёт организацию. На R0.3 вызывается только
	// служебной командой alveola tenant create (регистрации ещё нет,
	// R0.4.3).
	CreateTenant(ctx context.Context, req CreateTenantRequest) (CreateTenantResponse, error)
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
	StatusSuspendedNonpayment = domain.StatusSuspendedNonpayment
	StatusBlockedAdmin        = domain.StatusBlockedAdmin
	StatusPendingDeletion     = domain.StatusPendingDeletion

	ChannelEmail = domain.ChannelEmail
	ChannelPush  = domain.ChannelPush
	ChannelSMS   = domain.ChannelSMS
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

// CreateTenantRequest — alveola.tenant.v1.CreateTenantRequest. Поля
// owner_email и idempotency_key добавит регистрация (R0.4.3): служебная
// команда владельца не создаёт и повторов не получает.
type CreateTenantRequest struct {
	Name string
	// Plan — тариф; пустой — PLAN_TRIAL (умолчание контракта).
	Plan Plan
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
