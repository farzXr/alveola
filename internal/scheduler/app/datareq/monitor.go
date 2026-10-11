package datareq

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/platform/clock"
	"alveola/internal/scheduler/domain"
	tenantport "alveola/internal/tenant/port"
)

// Risk — степень угрозы нормативному сроку заявки (10k/08, RiskSeverity).
type Risk string

// Степени угрозы. Пороги — в сутках, не в процентах: 30-дневный срок
// фиксирован (NFR-COMPL-1), и 7 суток — реальный запас на ручное
// вмешательство (10k/08, thresholds).
const (
	// RiskWarning — до срока 7 суток и меньше.
	RiskWarning Risk = "warning"
	// RiskCritical — до срока 2 суток и меньше.
	RiskCritical Risk = "critical"
	// RiskBreached — срок прошёл: уже не инженерная задача, а инцидент
	// соответствия (уведомить ответственного за обработку персональных
	// данных, 13-runbook.md, 4.34).
	RiskBreached Risk = "breached"
)

// Пороги степеней угрозы.
const (
	WarnBefore     = 7 * 24 * time.Hour
	CriticalBefore = 2 * 24 * time.Hour
)

// RisksMetric — заявки под угрозой срока по степени (AL-SCHED-FR47 — по
// risk="breached"). Метка — степень угрозы, без организаций и заявок.
const RisksMetric = "alveola_scheduler_data_requests_at_risk"

// AtRisk — заявка под угрозой срока (10k/08, AtRisk).
type AtRisk struct {
	RequestID uuid.UUID
	TenantID  uuid.UUID
	Kind      tenantport.DataRequestKind
	DueAt     time.Time
	Remaining time.Duration
	Risk      Risk
}

// Monitor — наблюдатель сроков заявок (10k/08): провал 30-дневного срока
// обнаруживается метрикой, а не жалобой субъекта данных. Заявка, задание
// которой отброшено после исчерпания попыток или ждёт в занятой очереди,
// остаётся в PENDING или IN_PROGRESS и молчит — монитор её видит.
type Monitor struct {
	tenants tenantport.Tenant
	clock   clock.Clock
	logger  *slog.Logger
}

// NewMonitor — наблюдатель над портом заявок; регистрирует показатель
// RisksMetric (считается при каждом сборе метрик по заявкам в базе — у
// любой реплики одно значение).
func NewMonitor(tenants tenantport.Tenant, clk clock.Clock, mp metric.MeterProvider, logger *slog.Logger) (*Monitor, error) {
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	if logger == nil {
		logger = slog.Default()
	}
	m := &Monitor{tenants: tenants, clock: clk, logger: logger}
	meter := mp.Meter("alveola/internal/scheduler")
	gauge, err := meter.Int64ObservableGauge(RisksMetric,
		metric.WithDescription("Незавершённые заявки на выгрузку и удаление данных под угрозой срока NFR-COMPL-1 по степени: warning, critical, breached"))
	if err != nil {
		return nil, err
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		risks, err := m.Check(ctx)
		if err != nil {
			// Без значения ряд пропадает — правило AL-SCHED-FR47 считает
			// отсутствие показателя тоже поводом посмотреть (absent).
			m.logger.WarnContext(ctx, "сроки заявок не прочитаны", "err", err)
			return nil
		}
		counts := map[Risk]int64{RiskWarning: 0, RiskCritical: 0, RiskBreached: 0}
		for _, r := range risks {
			counts[r.Risk]++
		}
		for risk, n := range counts {
			o.ObserveInt64(gauge, n, metric.WithAttributes(attribute.String("risk", string(risk))))
		}
		return nil
	}, gauge)
	if err != nil {
		return nil, fmt.Errorf("scheduler: показатель сроков заявок: %w", err)
	}
	return m, nil
}

// Check — незавершённые заявки под угрозой срока. Готовая выгрузка (READY)
// исполнена в срок — она не под угрозой. Прерванное удаление (FAILED,
// R1.5.3) — под угрозой: обязанность удалить данные с отказом шага не
// исчезает (возобновление — alveola data retry); прерванную выгрузку
// Owner видит и запрашивает заново.
func (m *Monitor) Check(ctx context.Context) ([]AtRisk, error) {
	open, err := collect(ctx, func(cursor string) ([]tenantport.DataRequestInfo, string, error) {
		r, err := m.tenants.ListDataRequests(ctx, tenantport.ListDataRequestsRequest{
			Statuses: []tenantport.DataRequestStatus{tenantport.DataRequestPending, tenantport.DataRequestInProgress,
				tenantport.DataRequestFailed},
			Page: tenantport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Requests, r.Page.NextCursor, err
	})
	if err != nil {
		return nil, err
	}
	t := now(m.clock)
	var out []AtRisk
	for _, r := range open {
		if r.Status == tenantport.DataRequestFailed && r.Kind != tenantport.DataRequestDeletion {
			continue
		}
		remaining := r.DueAt.Sub(t)
		risk := classify(remaining)
		if risk == "" {
			continue
		}
		out = append(out, AtRisk{RequestID: r.RequestID, TenantID: r.TenantID, Kind: r.Kind, DueAt: r.DueAt,
			Remaining: remaining, Risk: risk})
	}
	return out, nil
}

// classify — степень угрозы по остатку срока; пусто — угрозы нет.
func classify(remaining time.Duration) Risk {
	switch {
	case remaining <= 0:
		return RiskBreached
	case remaining <= CriticalBefore:
		return RiskCritical
	case remaining <= WarnBefore:
		return RiskWarning
	}
	return ""
}

// Run — ежедневная проверка сроков (deadline-check, 10k/03): заявки под
// угрозой — в журнал с уровнем по степени (ответственному за соответствие
// нужен перечень, а метрика даёт только число).
func (m *Monitor) Run(ctx context.Context) (domain.Stats, error) {
	risks, err := m.Check(ctx)
	if err != nil {
		return domain.Stats{}, fmt.Errorf("проверка сроков заявок: %w", err)
	}
	for _, r := range risks {
		level := slog.LevelWarn
		if r.Risk != RiskWarning {
			level = slog.LevelError
		}
		m.logger.Log(ctx, level, "заявка на данные под угрозой срока NFR-COMPL-1", "request_id", r.RequestID,
			"tenant_id", r.TenantID, "kind", r.Kind, "due_at", r.DueAt, "remaining", r.Remaining.Round(time.Minute),
			"risk", r.Risk)
	}
	return domain.Stats{Items: int64(len(risks))}, nil
}
