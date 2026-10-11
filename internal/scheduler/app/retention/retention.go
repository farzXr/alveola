// Package retention — смена срока хранения существующих показаний при
// смене тарифа (решение Р-7: «при смене тарифа или ручном переопределении
// Scheduler выполняет ALTER TABLE … UPDATE retention_days и MATERIALIZE
// TTL»; C4 L4 10k/04 — срок по тарифу с учётом индивидуального
// расширения, FR-45).
//
// Штатное удаление устаревших показаний выполняет TTL ClickHouse по
// колонке retention_days каждой строки (R0.6.5), а не планировщик.
// Здесь — только случай, который TTL не покрывает: срок изменился у уже
// записанных строк.
package retention

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// Service — приведение срока хранения показаний организации к сроку её
// тарифа.
type Service struct {
	tenants   tenantport.Tenant
	telemetry aggregationport.TelemetryAggregation
	logger    *slog.Logger
}

// New собирает сервис над портами Tenant Management и Telemetry
// Aggregation.
func New(tenants tenantport.Tenant, telemetry aggregationport.TelemetryAggregation, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{tenants: tenants, telemetry: telemetry, logger: logger}
}

// Apply приводит срок хранения показаний организации tenantID к
// эффективному сроку её тарифа (GetPlanLimits — тариф с учётом
// неистёкшего расширения). Срок из события не берётся: событие смены
// статуса несёт тариф, но не расширение, а источник истины пределов —
// Tenant Management (решение Р-11).
//
// Идемпотентно: при том же сроке Telemetry Aggregation ничего не меняет,
// поэтому повтор доставки и событие без смены тарифа (окончание пробного
// периода: Trial → PENDING_PAYMENT, срок тот же) безопасны.
func (s *Service) Apply(ctx context.Context, tenantID uuid.UUID) error {
	limits, err := s.tenants.GetPlanLimits(ctx, tenantport.GetPlanLimitsRequest{TenantID: tenantID})
	if err != nil {
		return fmt.Errorf("scheduler: пределы тарифа организации: %w", err)
	}
	resp, err := s.telemetry.UpdateRetention(ctx, aggregationport.UpdateRetentionRequest{
		TenantID: tenantID, RetentionDays: limits.HistoryRetentionDays,
	})
	if err != nil {
		return fmt.Errorf("scheduler: срок хранения показаний: %w", err)
	}
	if resp.MaterializationStarted {
		s.logger.InfoContext(ctx, "срок хранения показаний изменён, пересчёт времени жизни запущен",
			"tenant_id", tenantID, "retention_days", limits.HistoryRetentionDays, "affected_rows", resp.AffectedRows)
	}
	return nil
}
