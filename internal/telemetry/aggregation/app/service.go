package app

import (
	"context"
	"io"

	"alveola/internal/telemetry/aggregation/app/history"
	"alveola/internal/telemetry/aggregation/app/latest"
	"alveola/internal/telemetry/aggregation/app/lifecycle"
	"alveola/internal/telemetry/aggregation/port"
)

// Service — входящий порт модуля целиком: каждый метод порта передаётся
// сценарию своего пакета app/* (текущие показания — latest, история —
// history, шаги жизненного цикла данных — lifecycle).
type Service struct {
	latest    *latest.Service
	history   *history.Service
	lifecycle *lifecycle.Service
}

var _ port.TelemetryAggregation = (*Service)(nil)

// New собирает порт из сценариев.
func New(l *latest.Service, h *history.Service, lc *lifecycle.Service) *Service {
	return &Service{latest: l, history: h, lifecycle: lc}
}

// GetLatestReadings — latest.Service.GetLatestReadings.
func (s *Service) GetLatestReadings(ctx context.Context, req port.GetLatestReadingsRequest) (port.GetLatestReadingsResponse, error) {
	return s.latest.GetLatestReadings(ctx, req)
}

// GetHistory — history.Service.GetHistory.
func (s *Service) GetHistory(ctx context.Context, req port.GetHistoryRequest) (port.GetHistoryResponse, error) {
	return s.history.GetHistory(ctx, req)
}

// UpdateRetention — lifecycle.Service.UpdateRetention.
func (s *Service) UpdateRetention(ctx context.Context, req port.UpdateRetentionRequest) (port.UpdateRetentionResponse, error) {
	return s.lifecycle.UpdateRetention(ctx, req)
}

// ExportHistory — lifecycle.Service.ExportHistory.
func (s *Service) ExportHistory(ctx context.Context, req port.ExportHistoryRequest, w io.Writer) (port.ExportHistoryResponse, error) {
	return s.lifecycle.ExportHistory(ctx, req, w)
}

// PurgeTenantData — lifecycle.Service.PurgeTenantData.
func (s *Service) PurgeTenantData(ctx context.Context, req port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	return s.lifecycle.PurgeTenantData(ctx, req)
}
