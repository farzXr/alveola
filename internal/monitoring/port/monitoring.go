package port

import (
	"context"

	"github.com/google/uuid"

	"alveola/internal/monitoring/domain"
	domainalerts "alveola/internal/monitoring/domain/alerts"
)

// MonitoringRules — входящий порт модуля:
// alveola.monitoringrules.v1.MonitoringRulesService (00-conventions.md,
// раздел 2.2). На R0–R1 его реализует internal/monitoring/app внутри
// процесса, на R2 — gRPC-клиент того же сервиса.
//
// Объявлены только реализованные методы. ListAlerts — в объёме,
// нужном текущим показаниям (R0.6.7: число открытых тревог устройства);
// фильтры по периоду, площадкам и видам тревог, правила и жизненный цикл
// тревоги добавят задачи R0.7.
type MonitoringRules interface {
	// ListAlerts — тревоги организации постранично в порядке
	// идентификаторов (UUIDv7 — порядок срабатывания). Тревоги других
	// организаций не возвращаются (RLS схемы rules).
	ListAlerts(ctx context.Context, req ListAlertsRequest) (ListAlertsResponse, error)
}

// Перечисления и сообщения контракта — из domain, псевдонимами.
type (
	Alert      = domainalerts.Alert
	AlertState = domainalerts.State
	AlertKind  = domainalerts.Kind
	Severity   = domain.Severity
	Metric     = domain.Metric
)

// Значения перечисления AlertState.
const (
	AlertStateFiring       = domainalerts.StateFiring
	AlertStateAcknowledged = domainalerts.StateAcknowledged
	AlertStateResolved     = domainalerts.StateResolved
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

// ListAlertsRequest — сообщение ListAlertsRequest. Поля range,
// site_filter и kinds добавит задача, которая начнёт их обрабатывать
// (R0.7).
type ListAlertsRequest struct {
	TenantID uuid.UUID
	// DeviceID — устройство; uuid.Nil — все устройства организации.
	DeviceID uuid.UUID
	// States — состояния; пусто — все.
	States []AlertState
	Page   PageRequest
}

// ListAlertsResponse — сообщение ListAlertsResponse (AlertPage).
type ListAlertsResponse struct {
	Alerts []Alert
	Page   PageResponse
}
