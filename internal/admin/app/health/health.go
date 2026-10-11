// Package health — сводка состояния платформы (FR-36, US-803; C4 L4 10j/09
// Platform Health Collector; R1.7.2): инциденты из оповещений
// Alertmanager и объявленные дежурным, окна планового обслуживания,
// состояние и фактическая доступность за 30 суток.
//
// Отступление от 10j/09: сводка строится по таблицам инцидентов и окон
// (audit.platform_incidents, audit.maintenance_windows), а не запросом к
// Prometheus при каждом обращении. Описание getPlatformStatus в
// alveola-api.yaml требует, чтобы сводка не зависела от средств
// наблюдаемости: иначе отказ Prometheus делал бы недоступной и сводку о
// нём. Показатели SLO по сервисам (ServiceHealth, BudgetStatus 10j/09) —
// на дашборде Grafana (R1.7.1), ссылка на него — dashboardUrl ответа.
package health

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"alveola/internal/admin/domain"
	"alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
)

// Repository — хранилище инцидентов и окон (repo.Health).
type Repository interface {
	// RecordAlert — инцидент оповещения по ключу inc.AlertKey: открытого
	// нет — создаётся; завершение (inc.ResolvedAt) закрывает открытый, а
	// если открытого нет (уведомление о срабатывании не дошло) —
	// записывает завершённый, один на ключ и начало. Возвращает
	// идентификатор инцидента.
	RecordAlert(ctx context.Context, inc domain.Incident) (uuid.UUID, error)
	// OpenManual — инцидент, объявленный дежурным.
	OpenManual(ctx context.Context, inc domain.Incident) error
	// Resolve — завершение открытого инцидента; открытого с таким
	// идентификатором нет — domain.ErrIncidentNotFound.
	Resolve(ctx context.Context, id uuid.UUID, at time.Time) error
	// Incidents — открытые и завершённые не раньше since.
	Incidents(ctx context.Context, since time.Time) ([]domain.Incident, error)
	// AddWindow — объявленное окно обслуживания.
	AddWindow(ctx context.Context, w domain.MaintenanceWindow) error
	// CancelWindow — отмена окна; нет неотменённого — domain.ErrWindowNotFound.
	CancelWindow(ctx context.Context, id uuid.UUID, at time.Time) error
	// Windows — неотменённые окна, окончившиеся не раньше since.
	Windows(ctx context.Context, since time.Time) ([]domain.MaintenanceWindow, error)
}

// RecentIncidents — сколько суток сводка показывает завершённые инциденты:
// клиент, заметивший сбой вчера, видит, что он был на стороне платформы.
const RecentIncidents = 7 * 24 * time.Hour

// MaxIncidents — предел перечня инцидентов в ответе.
const MaxIncidents = 50

// Service реализует port.PlatformHealth внутри процесса (R0–R1) и
// служебные операции дежурного без RPC (подкоманда alveola status,
// 00-conventions.md, раздел 2.2).
type Service struct {
	repo         Repository
	clock        clock.Clock
	dashboardURL string
}

var _ port.PlatformHealth = (*Service)(nil)

// New — сводка над хранилищем; dashboardURL — ссылка на панели
// показателей для ответа (status.dashboard_url, может быть пустой).
func New(repo Repository, clk clock.Clock, dashboardURL string) *Service {
	return &Service{repo: repo, clock: clk, dashboardURL: dashboardURL}
}

// RecordPlatformAlert — port.PlatformHealth.
func (s *Service) RecordPlatformAlert(ctx context.Context, req port.RecordPlatformAlertRequest) (port.RecordPlatformAlertResponse, error) {
	raw, ok := req.Labels[port.StatusPageLabel]
	if !ok || raw == "" {
		return port.RecordPlatformAlertResponse{}, nil
	}
	if req.AlertName == "" {
		return port.RecordPlatformAlertResponse{}, apperr.New(apperr.Invalid, "admin: у оповещения нет имени")
	}
	impact, err := domain.ParseImpact(raw)
	if err != nil {
		return port.RecordPlatformAlertResponse{}, apperr.Wrap(apperr.Invalid, err)
	}
	severity := domain.DefaultSeverity(impact)
	if v := req.Labels[port.IncidentSeverityLabel]; v != "" {
		if severity, err = domain.ParseSeverity(v); err != nil {
			return port.RecordPlatformAlertResponse{}, apperr.Wrap(apperr.Invalid, err)
		}
	}
	summary := req.Summary
	if summary == "" {
		summary = domain.DefaultSummary(impact)
	}
	if summary, err = domain.CheckSummary(summary); err != nil {
		return port.RecordPlatformAlertResponse{}, apperr.Wrap(apperr.Invalid, err)
	}
	started := req.StartedAt
	if started.IsZero() {
		started = s.clock.Now()
	}
	id, err := uuid.NewV7()
	if err != nil {
		return port.RecordPlatformAlertResponse{}, err
	}
	inc := domain.Incident{
		ID: id, Source: domain.SourceAlert, AlertKey: domain.AlertKey(req.AlertName, req.Labels),
		AlertName: req.AlertName, Severity: severity, Impact: impact, Summary: summary, StartedAt: started.UTC(),
	}
	if req.ResolvedAt != nil {
		at := req.ResolvedAt.UTC()
		if at.Before(inc.StartedAt) {
			at = inc.StartedAt
		}
		inc.ResolvedAt = &at
	}
	if id, err = s.repo.RecordAlert(ctx, inc); err != nil {
		return port.RecordPlatformAlertResponse{}, err
	}
	return port.RecordPlatformAlertResponse{IncidentID: id}, nil
}

// GetPlatformStatus — port.PlatformHealth.
func (s *Service) GetPlatformStatus(ctx context.Context, _ port.GetPlatformStatusRequest) (port.GetPlatformStatusResponse, error) {
	now := s.clock.Now().UTC()
	incidents, err := s.repo.Incidents(ctx, now.Add(-domain.AvailabilityWindow))
	if err != nil {
		return port.GetPlatformStatusResponse{}, err
	}
	// Месячный предел обслуживания считается с начала календарного месяца,
	// в который попадает начало окна доступности.
	windows, err := s.repo.Windows(ctx, domain.MonthStart(now.Add(-domain.AvailabilityWindow)))
	if err != nil {
		return port.GetPlatformStatusResponse{}, err
	}
	a := domain.Assess(now, incidents, windows)
	resp := port.GetPlatformStatusResponse{
		State: a.State, Availability30d: a.Availability30d, DashboardURL: s.dashboardURL,
		Maintenance: currentWindow(now, windows), Incidents: []port.PlatformIncident{},
	}
	slices.SortFunc(incidents, func(a, b domain.Incident) int { return b.StartedAt.Compare(a.StartedAt) })
	for _, i := range incidents {
		if !i.Open() && i.ResolvedAt.Before(now.Add(-RecentIncidents)) {
			continue
		}
		if len(resp.Incidents) == MaxIncidents {
			break
		}
		resp.Incidents = append(resp.Incidents, port.PlatformIncident{
			IncidentID: i.ID, Severity: i.Severity, Summary: i.Summary, StartedAt: i.StartedAt, ResolvedAt: i.ResolvedAt})
	}
	return resp, nil
}

// currentWindow — идущее окно либо ближайшее будущее.
func currentWindow(now time.Time, windows []domain.MaintenanceWindow) *port.MaintenanceWindow {
	var best *domain.MaintenanceWindow
	for i := range windows {
		w := &windows[i]
		if w.CancelledAt != nil || !w.To.After(now) {
			continue
		}
		if best == nil || w.From.Before(best.From) {
			best = w
		}
	}
	if best == nil {
		return nil
	}
	return &port.MaintenanceWindow{From: best.From, To: best.To, Description: best.Description,
		CriticalDeliveryPreserved: best.CriticalDeliveryPreserved}
}

// OpenIncident — инцидент, объявленный дежурным (13-runbook.md: 4.4, 4.5,
// 4.27 — «уведомить клиентов через страницу состояния»). Нулевое начало —
// сейчас.
func (s *Service) OpenIncident(ctx context.Context, severity domain.Severity, impact domain.Impact, summary string, startedAt time.Time) (uuid.UUID, error) {
	text, err := domain.CheckSummary(summary)
	if err != nil {
		return uuid.Nil, apperr.Wrap(apperr.Invalid, err)
	}
	if startedAt.IsZero() {
		startedAt = s.clock.Now()
	}
	if startedAt.After(s.clock.Now()) {
		return uuid.Nil, apperr.New(apperr.Invalid, "admin: начало инцидента в будущем")
	}
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, err
	}
	inc := domain.Incident{ID: id, Source: domain.SourceManual, Severity: severity, Impact: impact,
		Summary: text, StartedAt: startedAt.UTC()}
	if err := s.repo.OpenManual(ctx, inc); err != nil {
		return uuid.Nil, err
	}
	return inc.ID, nil
}

// ResolveIncident — завершение инцидента (любого источника: дежурный
// вправе закрыть и инцидент оповещения, которое Alertmanager не завершил).
// Нулевой момент — сейчас.
func (s *Service) ResolveIncident(ctx context.Context, id uuid.UUID, at time.Time) error {
	if at.IsZero() {
		at = s.clock.Now()
	}
	if err := s.repo.Resolve(ctx, id, at.UTC()); err != nil {
		return notFound(err)
	}
	return nil
}

// AnnounceMaintenance — объявление окна планового обслуживания
// (13-runbook.md, раздел 5).
func (s *Service) AnnounceMaintenance(ctx context.Context, from, to time.Time, description string, preserved bool) (domain.MaintenanceWindow, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return domain.MaintenanceWindow{}, err
	}
	w, err := domain.NewMaintenanceWindow(id, from, to, description, preserved, s.clock.Now())
	if err != nil {
		return domain.MaintenanceWindow{}, apperr.Wrap(apperr.Invalid, err)
	}
	if err := s.repo.AddWindow(ctx, w); err != nil {
		return domain.MaintenanceWindow{}, err
	}
	return w, nil
}

// CancelMaintenance — отмена объявленного окна.
func (s *Service) CancelMaintenance(ctx context.Context, id uuid.UUID) error {
	if err := s.repo.CancelWindow(ctx, id, s.clock.Now().UTC()); err != nil {
		return notFound(err)
	}
	return nil
}

// notFound — вид NotFound для «инцидента или окна нет».
func notFound(err error) error {
	if errors.Is(err, domain.ErrIncidentNotFound) || errors.Is(err, domain.ErrWindowNotFound) {
		return apperr.Wrap(apperr.NotFound, err)
	}
	return err
}
