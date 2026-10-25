package port

import (
	"context"
	"time"

	"github.com/google/uuid"

	"alveola/internal/monitoring/domain"
	domainalerts "alveola/internal/monitoring/domain/alerts"
)

// MonitoringRules — входящий порт модуля:
// alveola.monitoringrules.v1.MonitoringRulesService (00-conventions.md,
// раздел 2.2). На R0–R1 его реализует internal/monitoring/app внутри
// процесса, на R2 — gRPC-клиент того же сервиса.
//
// Объявлены только реализованные методы: правила (R0.7.1), чтение
// тревог (R0.6.7, фильтры журнала — R0.7.2), подтверждение (R0.7.5),
// ручное закрытие (R1.6.1).
type MonitoringRules interface {
	// CreateRule создаёт пороговое правило устройства (FR-21, FR-21a).
	// Устройство чужой организации и несуществующее — apperr.NotFound
	// (FR-51); исчерпан предел правил на устройство — apperr.QuotaExceeded
	// с ресурсом rules (FR-24): предел — из GetPlanLimits Tenant
	// Management, занятое считается здесь под консультативной блокировкой
	// по устройству в транзакции вставки (решение Р-11); нарушение
	// инвариантов — apperr.Invalid с полями.
	CreateRule(ctx context.Context, req CreateRuleRequest) (CreateRuleResponse, error)
	// UpdateRule изменяет поля правила из UpdateMask (FR-52). Версия не
	// совпала с IfMatch — apperr.PreconditionFailed; правила нет —
	// apperr.NotFound.
	UpdateRule(ctx context.Context, req UpdateRuleRequest) (UpdateRuleResponse, error)
	// GetRule — правило организации; удалённого, чужого и
	// несуществующего нет (apperr.NotFound).
	GetRule(ctx context.Context, req GetRuleRequest) (GetRuleResponse, error)
	// ListRules — правила организации постранично, новые первыми.
	ListRules(ctx context.Context, req ListRulesRequest) (ListRulesResponse, error)
	// DeleteRule удаляет правило (мягко, FR-52): из оценки оно
	// исключается сразу, состояние оценки удаляется в той же транзакции.
	DeleteRule(ctx context.Context, req DeleteRuleRequest) (DeleteRuleResponse, error)
	// CountRules — занятое правилами для отчёта об использовании (FR-11).
	CountRules(ctx context.Context, req CountRulesRequest) (CountRulesResponse, error)
	// GetAlert — тревога организации; чужая и несуществующая —
	// apperr.NotFound (FR-51).
	GetAlert(ctx context.Context, req GetAlertRequest) (GetAlertResponse, error)
	// AcknowledgeAlert подтверждает тревогу (FR-29): FIRING →
	// ACKNOWLEDGED, запланированные напоминания отменяются, событие
	// AlertStateChanged уходит в Notifications. Повтор — тревога как есть
	// (идемпотентно); закрытая — apperr.Conflict; чужая и
	// несуществующая — apperr.NotFound.
	AcknowledgeAlert(ctx context.Context, req AcknowledgeAlertRequest) (AcknowledgeAlertResponse, error)
	// ResolveAlert закрывает тревогу вручную с обязательным комментарием
	// (FR-22d): FIRING или ACKNOWLEDGED → RESOLVED с основанием MANUAL,
	// состояние оценки правила сбрасывается (продолжающееся нарушение
	// создаёт новую тревогу), напоминания отменяются, AlertStateChanged
	// уходит в Notifications. Закрытая — apperr.Conflict; комментарий вне
	// 3–500 символов — apperr.Invalid; чужая и несуществующая —
	// apperr.NotFound.
	ResolveAlert(ctx context.Context, req ResolveAlertRequest) (ResolveAlertResponse, error)
	// PurgeTenantData — удаление данных организации (FR-47; R1.5.3):
	// правила, тревоги, состояние оценки, проекция площадок устройств.
	// Идемпотентно. Вызывает планировщик (шаг саги).
	PurgeTenantData(ctx context.Context, req PurgeTenantDataRequest) (PurgeTenantDataResponse, error)
	// ListAlerts — тревоги организации постранично, новые первыми (по
	// убыванию идентификатора — UUIDv7, порядок срабатывания; журнал
	// тревог, FR-31). Тревоги других организаций не возвращаются (RLS
	// схемы rules).
	ListAlerts(ctx context.Context, req ListAlertsRequest) (ListAlertsResponse, error)
}

// Перечисления и сообщения контракта — из domain, псевдонимами.
type (
	Alert           = domainalerts.Alert
	AlertState      = domainalerts.State
	AlertKind       = domainalerts.Kind
	AlertResolution = domainalerts.Resolution
	Severity        = domain.Severity
	Metric          = domain.Metric
	Operator        = domain.Operator
	RuleScope       = domain.Scope
)

// Значения перечисления AlertState.
const (
	AlertStateFiring       = domainalerts.StateFiring
	AlertStateAcknowledged = domainalerts.StateAcknowledged
	AlertStateResolved     = domainalerts.StateResolved
)

// Значения перечислений AlertKind и AlertResolution.
const (
	KindThresholdBreach = domainalerts.KindThresholdBreach
	KindDeviceOffline   = domainalerts.KindDeviceOffline

	ResolutionRecoveryConfirmed = domainalerts.ResolutionRecoveryConfirmed
	ResolutionManual            = domainalerts.ResolutionManual
	ResolutionDeviceOnline      = domainalerts.ResolutionDeviceOnline
	ResolutionDeviceUnbound     = domainalerts.ResolutionDeviceUnbound
	ResolutionRuleDeleted       = domainalerts.ResolutionRuleDeleted
)

// OfflineReason — причина тревоги о потере связи (R1.2.5).
type OfflineReason = domainalerts.OfflineReason

// Значения OfflineReason.
const (
	OfflineHeartbeatTimeout = domainalerts.OfflineHeartbeatTimeout
	OfflineNotReturned      = domainalerts.OfflineNotReturned
)

// ActorType — тип актора перехода тревоги (AlertStateChanged.actor_type).
type ActorType = domainalerts.ActorType

// Значения ActorType.
const (
	ActorSystem           = domainalerts.ActorSystem
	ActorUser             = domainalerts.ActorUser
	ActorPlatformOperator = domainalerts.ActorPlatformOperator
)

// Значения перечислений правила (alveola.common.v1.Metric,
// ComparisonOperator, Severity, RuleScope).
const (
	RuleMetricCO2PPM       = domain.MetricCO2PPM
	RuleMetricTemperatureC = domain.MetricTemperatureC
	RuleMetricHumidityPct  = domain.MetricHumidityPct
	RuleMetricAQI          = domain.MetricAQI

	OperatorGT  = domain.OperatorGT
	OperatorGTE = domain.OperatorGTE
	OperatorLT  = domain.OperatorLT
	OperatorLTE = domain.OperatorLTE

	RuleSeverityInfo     = domain.SeverityInfo
	RuleSeverityWarning  = domain.SeverityWarning
	RuleSeverityCritical = domain.SeverityCritical

	RuleScopeDevice = domain.ScopeDevice
	RuleScopeSite   = domain.ScopeSite
)

// Значения по умолчанию необязательных полей правила (ThresholdRule):
// выдержка 60 с и период напоминания 900 с. Gateway подставляет их,
// когда клиент сбрасывает поле в null при частичном изменении.
const (
	DefaultForDurationSec    = int32(domain.DefaultForDuration / time.Second)
	DefaultRepeatIntervalSec = int32(domain.DefaultRepeatInterval / time.Second)
)

// Пределы страницы ListAlerts (alveola.common.v1.PageRequest).
const (
	DefaultPageLimit = 50
	MaxPageLimit     = 200
)

// PageRequest — alveola.common.v1.PageRequest: Limit 0 — DefaultPageLimit,
// не больше MaxPageLimit.
type PageRequest struct {
	Cursor string
	Limit  int32
}

// PageResponse — alveola.common.v1.PageResponse: пустой NextCursor —
// страница последняя.
type PageResponse struct {
	NextCursor string
}

// ThresholdRule — сообщение ThresholdRule. InheritedFromSite не
// перенесено: правил площадки до R1.3 нет.
type ThresholdRule struct {
	RuleID   uuid.UUID
	TenantID uuid.UUID
	DeviceID uuid.UUID
	Metric   Metric
	Operator Operator
	Value    float64
	Scope    RuleScope
	// SiteID — площадка правила площадки; uuid.Nil у правила устройства.
	SiteID uuid.UUID
	// EffectiveSiteID — площадка в области действия (поле 18, R1.3.7):
	// у правила площадки — она сама, у правила устройства — текущая
	// площадка устройства; uuid.Nil — устройство нераспределено.
	EffectiveSiteID uuid.UUID
	// HysteresisValue — порог возврата; nil — не задан (умолчание по
	// оператору).
	HysteresisValue   *float64
	ForDurationSec    int32
	RepeatIntervalSec int32
	Severity          Severity
	Enabled           bool
	CreatedAt         time.Time
	UpdatedAt         time.Time
	// ETag — версия представления (заголовок ETag, If-Match).
	ETag string
}

// CreateRuleRequest — сообщение CreateRuleRequest. Поле
// idempotency_key не перенесено: повтор отсекает Gateway (R0.4.3).
//
// Необязательные поля — указатели: в .proto у CreateRuleRequest нет
// признака присутствия (proto3 без optional), а «не задано» и «0»
// различаются — выдержка 0 означает срабатывание на первом показании, не
// задано — 60 с (FR-21a). Расхождение передано в R0.10.6.
type CreateRuleRequest struct {
	TenantID uuid.UUID
	// Scope — уровень правила; пусто — DEVICE.
	Scope    RuleScope
	DeviceID uuid.UUID
	SiteID   uuid.UUID
	Metric   Metric
	Operator Operator
	Value    float64
	// HysteresisValue — nil — умолчание по оператору.
	HysteresisValue *float64
	// ForDurationSec — nil — 60 с.
	ForDurationSec *int32
	// RepeatIntervalSec — nil — 900 с; 0 — без напоминаний.
	RepeatIntervalSec *int32
	// Severity — пусто — WARNING.
	Severity Severity
	// CreatedByUserID — пользователь, создающий правило: субъект записи
	// журнала действий организации (FR-35a, R2.7.1); uuid.Nil — запись не
	// ведётся.
	CreatedByUserID uuid.UUID
}

// CreateRuleResponse — сообщение CreateRuleResponse.
type CreateRuleResponse struct {
	Rule ThresholdRule
}

// Пути UpdateRuleRequest.UpdateMask — имена полей ThresholdRule в .proto.
const (
	FieldOperator          = "operator"
	FieldValue             = "value"
	FieldHysteresisValue   = "hysteresis_value"
	FieldForDurationSec    = "for_duration_sec"
	FieldRepeatIntervalSec = "repeat_interval_sec"
	FieldSeverity          = "severity"
	FieldEnabled           = "enabled"
)

// UpdateRuleRequest — сообщение UpdateRuleRequest: новые значения в Rule,
// изменяемые поля — в UpdateMask (обязательна: без неё «изменить только
// порог» выключило бы правило). HysteresisValue = nil при пути
// hysteresis_value в маске — сброс к умолчанию.
type UpdateRuleRequest struct {
	RuleID     uuid.UUID
	TenantID   uuid.UUID
	Rule       ThresholdRule
	UpdateMask []string
	// IfMatch — ожидаемая версия (ThresholdRule.ETag); пусто — без
	// проверки.
	IfMatch string
	// ChangedByUserID — пользователь, изменяющий правило: субъект записи
	// журнала действий организации (FR-35a, R2.7.1); uuid.Nil — запись не
	// ведётся.
	ChangedByUserID uuid.UUID
}

// UpdateRuleResponse — сообщение UpdateRuleResponse.
type UpdateRuleResponse struct {
	Rule ThresholdRule
}

// GetRuleRequest — сообщение GetRuleRequest.
type GetRuleRequest struct {
	RuleID   uuid.UUID
	TenantID uuid.UUID
}

// GetRuleResponse — сообщение GetRuleResponse.
type GetRuleResponse struct {
	Rule ThresholdRule
}

// ListRulesRequest — сообщение ListRulesRequest. Поле include_inherited
// не перенесено: правил площадки до R1.3 нет.
type ListRulesRequest struct {
	TenantID uuid.UUID
	// DeviceID — uuid.Nil — правила всех устройств.
	DeviceID uuid.UUID
	Page     PageRequest
	// SiteIDs — площадки; пусто — без отбора. Правило попадает в
	// выборку по площадке в области действия (EffectiveSiteID, R1.3.7):
	// у правила площадки — своей, у правила устройства — текущей площадке
	// устройства.
	SiteIDs []uuid.UUID
	// IncludeUnassigned — при непустом SiteIDs ещё и правила
	// нераспределённых устройств (R1.3.7).
	IncludeUnassigned bool
}

// ListRulesResponse — сообщение ListRulesResponse (ThresholdRuleList).
type ListRulesResponse struct {
	Rules []ThresholdRule
	Page  PageResponse
}

// DeleteRuleRequest — сообщение DeleteRuleRequest.
type DeleteRuleRequest struct {
	RuleID   uuid.UUID
	TenantID uuid.UUID
	// DeletedByUserID — пользователь, удаляющий правило: субъект записи
	// журнала действий организации (FR-35a, R2.7.1); uuid.Nil — запись не
	// ведётся.
	DeletedByUserID uuid.UUID
}

// DeleteRuleResponse — сообщение DeleteRuleResponse.
type DeleteRuleResponse struct {
	Deleted bool
}

// CountRulesRequest — сообщение CountRulesRequest.
type CountRulesRequest struct {
	TenantID uuid.UUID
}

// CountRulesResponse — сообщение CountRulesResponse.
type CountRulesResponse struct {
	TotalRuleCount         int32
	MaxRulesOnSingleDevice int32
}

// GetAlertRequest — сообщение GetAlertRequest.
type GetAlertRequest struct {
	AlertID  uuid.UUID
	TenantID uuid.UUID
}

// GetAlertResponse — сообщение GetAlertResponse.
type GetAlertResponse struct {
	Alert Alert
}

// AcknowledgeAlertRequest — сообщение AcknowledgeAlertRequest. Поле
// idempotency_key не перенесено: повтор отсекает Gateway (R0.4.3), а
// повторное подтверждение идемпотентно и без него.
type AcknowledgeAlertRequest struct {
	AlertID              uuid.UUID
	TenantID             uuid.UUID
	AcknowledgedByUserID uuid.UUID
}

// AcknowledgeAlertResponse — сообщение AcknowledgeAlertResponse.
type AcknowledgeAlertResponse struct {
	Alert Alert
}

// ResolveAlertRequest — сообщение ResolveAlertRequest. Поле
// idempotency_key не перенесено: повтор отсекает Gateway (R0.4.3).
type ResolveAlertRequest struct {
	AlertID          uuid.UUID
	TenantID         uuid.UUID
	ResolvedByUserID uuid.UUID
	// Comment — комментарий закрывшего, 3–500 символов (FR-22d).
	Comment string
}

// ResolveAlertResponse — сообщение ResolveAlertResponse.
type ResolveAlertResponse struct {
	Alert Alert
}

// TimeRange — alveola.common.v1.TimeRange: полуоткрытый интервал
// [From, To); нулевая граница — без границы.
type TimeRange struct {
	From time.Time
	To   time.Time
}

// SiteFilter — alveola.common.v1.SiteFilter: пустой перечень — все
// площадки в области действия вызывающего; иначе — тревоги этих площадок
// (снимок site_id) и, если IncludeUnassigned, тревоги нераспределённых
// устройств.
type SiteFilter struct {
	SiteIDs           []uuid.UUID
	IncludeUnassigned bool
}

// ListAlertsRequest — сообщение ListAlertsRequest.
type ListAlertsRequest struct {
	TenantID uuid.UUID
	// DeviceID — устройство; uuid.Nil — все устройства организации.
	DeviceID uuid.UUID
	// States — состояния; пусто — все.
	States []AlertState
	// Range — интервал по моменту срабатывания (triggered_at).
	Range      TimeRange
	SiteFilter SiteFilter
	// Kinds — виды; пусто — все.
	Kinds []AlertKind
	Page  PageRequest
}

// ListAlertsResponse — сообщение ListAlertsResponse (AlertPage).
type ListAlertsResponse struct {
	Alerts []Alert
	Page   PageResponse
}

// PurgeTenantDataRequest — сообщение PurgeTenantDataRequest (R1.5.3).
type PurgeTenantDataRequest struct {
	TenantID      uuid.UUID
	DataRequestID uuid.UUID
}

// PurgeTenantDataResponse — сообщение PurgeTenantDataResponse (R1.5.3).
type PurgeTenantDataResponse struct {
	DeletedRules  int64
	DeletedAlerts int64
}
