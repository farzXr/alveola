package port

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"alveola/internal/admin/domain"
)

// PlatformAdmin — входящий порт модуля: alveola.admin.v1.PlatformAdminService
// (00-conventions.md, раздел 2.2). На R0–R1 его реализует
// internal/admin/app.Service внутри процесса, на R2 — gRPC-клиент того же
// сервиса.
//
// Объявлены методы журнала операторов (R1.4.2). Журнал действий в
// организациях (RecordActivity, QueryActivityLog) — R2.7.1, состояние
// платформы — задачи, которые его реализуют.
//
// Пишет журнал только точка входа консоли поддержки — НАПРЯМУЮ, не
// прикладные модули (06-data-contracts.md, раздел 4.2; admin.proto).
type PlatformAdmin interface {
	// RecordAdminAction — однофазная запись (SINGLE): чтение клиентских
	// данных (CLIENT_DATA_VIEWED) и отклонённая попытка (FAILED).
	// Нарушение правил записи — apperr.Invalid.
	RecordAdminAction(ctx context.Context, req RecordAdminActionRequest) (RecordAdminActionResponse, error)
	// BeginAdminAction — запись начала операции (BEGIN) ДО её выполнения:
	// падение между началом и завершением оставляет запись «начато, исход
	// неизвестен» (10j/04, auditFirstRule).
	BeginAdminAction(ctx context.Context, req BeginAdminActionRequest) (BeginAdminActionResponse, error)
	// CompleteAdminAction — вторая запись (COMPLETE) той же операции с
	// исходом: завершение — новая запись, а не изменение первой
	// (10j/08, completeException). Начала нет — apperr.NotFound; повтор
	// завершения — та же запись (идемпотентно).
	CompleteAdminAction(ctx context.Context, req CompleteAdminActionRequest) (CompleteAdminActionResponse, error)
	// QueryAdminLog — журнал операторов поперёк организаций для
	// сотрудника платформы (роль alveola_audit_reader, строка И-9),
	// новые записи первыми; название организации — расшифрованное, пустое
	// после уничтожения её ключа.
	QueryAdminLog(ctx context.Context, req QueryAdminLogRequest) (QueryAdminLogResponse, error)
}

// AdminAction — alveola.admin.v1.AdminAction без префикса.
type AdminAction = domain.AdminAction

// Действия.
const (
	ActionTenantBlocked      = domain.ActionTenantBlocked
	ActionTenantUnblocked    = domain.ActionTenantUnblocked
	ActionLimitOverrideSet   = domain.ActionLimitOverrideSet
	ActionDeviceForceRebound = domain.ActionDeviceForceRebound
	ActionClaimCodeReset     = domain.ActionClaimCodeReset
	ActionCertificateRevoked = domain.ActionCertificateRevoked
	ActionClientDataViewed   = domain.ActionClientDataViewed
)

// ReasonCode — код основания из закрытого перечня.
type ReasonCode = domain.ReasonCode

// Коды основания.
const (
	ReasonSupportRequest    = domain.ReasonSupportRequest
	ReasonTermsViolation    = domain.ReasonTermsViolation
	ReasonViolationResolved = domain.ReasonViolationResolved
	ReasonOwnershipTransfer = domain.ReasonOwnershipTransfer
	ReasonMFARequired       = domain.ReasonMFARequired
	ReasonPermissionDenied  = domain.ReasonPermissionDenied
)

// ActorType — alveola.common.v1.ActorType без префикса.
type ActorType string

// Типы субъекта.
const (
	ActorPlatformOperator ActorType = "PLATFORM_OPERATOR"
	ActorUser             ActorType = "USER"
	ActorSystem           ActorType = "SYSTEM"
)

// Actor — alveola.common.v1.Actor: кто выполнил действие.
type Actor struct {
	Type ActorType
	ID   string
}

// ActionPhase — alveola.admin.v1.ActionPhase без префикса.
type ActionPhase string

// Фазы записи.
const (
	PhaseSingle   ActionPhase = "SINGLE"
	PhaseBegin    ActionPhase = "BEGIN"
	PhaseComplete ActionPhase = "COMPLETE"
)

// ActionOutcome — alveola.admin.v1.ActionOutcome без префикса; пусто —
// исхода ещё нет (запись BEGIN).
type ActionOutcome string

// Исходы.
const (
	OutcomeSucceeded ActionOutcome = "SUCCEEDED"
	OutcomeFailed    ActionOutcome = "FAILED"
)

// RecordAdminActionRequest — alveola.admin.v1.RecordAdminActionRequest.
// Поле idempotency_key не перенесено: повтор изменяющих операций консоли
// отсекает Gateway (idem.Guard), а запись чтения повторять незачем —
// второе чтение и есть второе событие.
type RecordAdminActionRequest struct {
	// TenantID — затронутая организация; uuid.Nil — действие уровня
	// платформы (ПДн в записи такого действия не допускаются: шифровать
	// их нечем).
	TenantID   uuid.UUID
	Actor      Actor
	Action     AdminAction
	TargetType string
	TargetID   string
	ReasonCode ReasonCode
	Outcome    ActionOutcome
	// AfterState — состояние после действия (JSON); шифруется ключом
	// организации.
	AfterState json.RawMessage
	// ReasonDetail — причина, введённая сотрудником; шифруется ключом
	// организации вместе с AfterState.
	ReasonDetail string
}

// RecordAdminActionResponse — alveola.admin.v1.RecordAdminActionResponse.
type RecordAdminActionResponse struct {
	AuditID uuid.UUID
}

// BeginAdminActionRequest — alveola.admin.v1.BeginAdminActionRequest.
type BeginAdminActionRequest struct {
	TenantID   uuid.UUID
	Actor      Actor
	Action     AdminAction
	TargetType string
	TargetID   string
	ReasonCode ReasonCode
	// BeforeState — состояние до действия (JSON); шифруется.
	BeforeState  json.RawMessage
	ReasonDetail string
}

// BeginAdminActionResponse — alveola.admin.v1.BeginAdminActionResponse.
type BeginAdminActionResponse struct {
	CorrelationID uuid.UUID
}

// CompleteAdminActionRequest — alveola.admin.v1.CompleteAdminActionRequest.
type CompleteAdminActionRequest struct {
	CorrelationID uuid.UUID
	Outcome       ActionOutcome
	// FailureReason — текст отказа (FAILED); шифруется вместе с AfterState.
	FailureReason string
	AfterState    json.RawMessage
}

// CompleteAdminActionResponse — alveola.admin.v1.CompleteAdminActionResponse.
type CompleteAdminActionResponse struct {
	AuditID uuid.UUID
}

// TimeRange — alveola.common.v1.TimeRange: [From, To); нулевая граница —
// не задана.
type TimeRange struct {
	From time.Time
	To   time.Time
}

// PageRequest — alveola.common.v1.PageRequest: Limit 0 — 50, не больше 200.
type PageRequest struct {
	Cursor string
	Limit  int32
}

// PageResponse — alveola.common.v1.PageResponse: пусто — страница последняя.
type PageResponse struct {
	NextCursor string
}

// QueryAdminLogRequest — alveola.admin.v1.QueryAdminLogRequest.
type QueryAdminLogRequest struct {
	// TenantID — организация; uuid.Nil — все организации и записи уровня
	// платформы (только сотрудникам платформы).
	TenantID uuid.UUID
	Actions  []AdminAction
	// ActorID — идентификатор сотрудника; пусто — все.
	ActorID string
	Range   TimeRange
	Page    PageRequest
}

// AdminLogEntry — alveola.admin.v1.AdminLogEntry.
type AdminLogEntry struct {
	AuditID  uuid.UUID
	TenantID uuid.UUID
	// TenantName — название на момент действия; пусто — записи уровня
	// платформы либо ключ организации уничтожен (данные удалены).
	TenantName    string
	Actor         Actor
	Action        AdminAction
	TargetType    string
	TargetID      string
	ReasonCode    ReasonCode
	Phase         ActionPhase
	CorrelationID uuid.UUID
	Outcome       ActionOutcome
	OccurredAt    time.Time
}

// QueryAdminLogResponse — alveola.admin.v1.QueryAdminLogResponse.
type QueryAdminLogResponse struct {
	Entries []AdminLogEntry
	Page    PageResponse
}
