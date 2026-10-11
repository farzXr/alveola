package port

import (
	"context"
	"time"

	"github.com/google/uuid"

	"alveola/internal/admin/domain"
)

// PlatformHealth — состояние платформы (admin.proto: RecordPlatformAlert,
// GetPlatformStatus; FR-36, US-803; R1.7.2). Отдельный интерфейс, как
// KeyDestruction: его вызывают не консоль поддержки, а вебхук
// Alertmanager служебного слушателя и публичная операция getPlatformStatus
// клиентского API. Данных организаций сводка не содержит (10j/09).
type PlatformHealth interface {
	// RecordPlatformAlert — уведомление Alertmanager об оповещении.
	// Публикуется только оповещение с меткой StatusPageLabel (outage либо
	// degraded): срабатывание открывает инцидент (повтор того же
	// оповещения — тот же инцидент), завершение (ResolvedAt) — закрывает.
	// Оповещение без метки — пустой ответ (IncidentID = uuid.Nil): оно
	// технической природы и клиенту не показывается. Неверное значение
	// метки — apperr.Invalid.
	RecordPlatformAlert(ctx context.Context, req RecordPlatformAlertRequest) (RecordPlatformAlertResponse, error)
	// GetPlatformStatus — сводка, одинаковая для всех организаций (BR-21).
	GetPlatformStatus(ctx context.Context, req GetPlatformStatusRequest) (GetPlatformStatusResponse, error)
}

// Метки правил Prometheus, по которым оповещение попадает в сводку
// (deploy/monitoring/prometheus; проверяет scripts/check-alerts.py).
const (
	// StatusPageLabel — влияние на клиентов: outage (недоступность,
	// засчитывается в простой) либо degraded.
	StatusPageLabel = "status_page"
	// IncidentSeverityLabel — уровень инцидента sev1…sev3, если он не
	// следует из влияния (domain.DefaultSeverity).
	IncidentSeverityLabel = "incident_severity"
	// PublicSummaryAnnotation — аннотация правила с текстом для клиентов.
	PublicSummaryAnnotation = "public_summary"
)

// PlatformState — alveola.admin.v1.PlatformState без префикса.
type PlatformState = domain.State

// Состояния платформы.
const (
	StateOperational = domain.StateOperational
	StateDegraded    = domain.StateDegraded
	StateMajorOutage = domain.StateMajorOutage
	StateMaintenance = domain.StateMaintenance
)

// IncidentSeverity — уровень серьёзности инцидента (04-sla.md, раздел 4.1).
type IncidentSeverity = domain.Severity

// Уровни серьёзности.
const (
	SeveritySev1 = domain.SeveritySev1
	SeveritySev2 = domain.SeveritySev2
	SeveritySev3 = domain.SeveritySev3
)

// RecordPlatformAlertRequest — alveola.admin.v1.RecordPlatformAlertRequest.
type RecordPlatformAlertRequest struct {
	// AlertName — имя оповещения (идентификатор реестра, AL-…).
	AlertName string
	// Severity — уровень оповещения Prometheus (critical, warning);
	// справочно: уровень инцидента — из меток.
	Severity string
	// Summary — текст для клиентов (аннотация public_summary); пусто —
	// текст по влиянию (domain.DefaultSummary).
	Summary string
	// Labels — метки оповещения; по ним — ключ инцидента и влияние.
	Labels map[string]string
	// StartedAt — начало срабатывания; нулевое — момент приёма.
	StartedAt time.Time
	// ResolvedAt — завершение; nil — оповещение действует.
	ResolvedAt *time.Time
}

// RecordPlatformAlertResponse — alveola.admin.v1.RecordPlatformAlertResponse.
type RecordPlatformAlertResponse struct {
	// IncidentID — инцидент оповещения; uuid.Nil — оповещение не
	// публикуется.
	IncidentID uuid.UUID
}

// GetPlatformStatusRequest — alveola.admin.v1.GetPlatformStatusRequest.
type GetPlatformStatusRequest struct{}

// GetPlatformStatusResponse — alveola.admin.v1.GetPlatformStatusResponse.
type GetPlatformStatusResponse struct {
	State PlatformState
	// Availability30d — фактическая доступность за 30 суток, доля.
	Availability30d float64
	// Maintenance — идущее либо ближайшее объявленное окно; nil — нет.
	Maintenance *MaintenanceWindow
	// Incidents — открытые инциденты и завершённые за последние 7 суток,
	// новые первыми.
	Incidents []PlatformIncident
	// DashboardURL — ссылка на панели показателей; пусто — не задана.
	DashboardURL string
}

// MaintenanceWindow — alveola.admin.v1.MaintenanceWindow.
type MaintenanceWindow struct {
	From, To                  time.Time
	Description               string
	CriticalDeliveryPreserved bool
}

// PlatformIncident — alveola.admin.v1.PlatformIncident.
type PlatformIncident struct {
	IncidentID uuid.UUID
	Severity   IncidentSeverity
	Summary    string
	StartedAt  time.Time
	ResolvedAt *time.Time
}
