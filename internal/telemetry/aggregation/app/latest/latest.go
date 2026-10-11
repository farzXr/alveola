// Package latest — текущие показания устройств организации (FR-25a;
// C4 L4 10i: путь «gRPC API → Query Builder → ClickHouse Reader»):
// метод GetLatestReadings порта port.TelemetryAggregation (порт целиком
// собирает app.Service).
package latest

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/telemetry/aggregation/domain"
	"alveola/internal/telemetry/aggregation/port"
)

// Reader — чтение последних показаний из хранилища (10i/05, 10i/06).
// Предикат по организации — обязанность реализации, и он присутствует
// всегда, даже при заданном перечне устройств.
type Reader interface {
	Latest(ctx context.Context, tenantID uuid.UUID, deviceIDs []uuid.UUID, limit int) ([]domain.LatestReading, error)
}

// Service — текущие показания.
type Service struct {
	reader Reader
}

// New собирает сервис.
func New(reader Reader) *Service { return &Service{reader: reader} }

// GetLatestReadings возвращает последнее показание каждого устройства
// организации req.TenantID (или каждого из req.DeviceIDs).
func (s *Service) GetLatestReadings(ctx context.Context, req port.GetLatestReadingsRequest) (port.GetLatestReadingsResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetLatestReadingsResponse{}, apperr.New(apperr.Invalid, "aggregation: не задана организация")
	}
	devices := slices.Clone(req.DeviceIDs)
	slices.SortFunc(devices, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	devices = slices.Compact(devices)
	if len(devices) > domain.MaxLatestDevices {
		return port.GetLatestReadingsResponse{}, apperr.InvalidInput(
			apperr.Violation{Pointer: "/query/deviceIds", Detail: fmt.Sprintf("не больше %d устройств", domain.MaxLatestDevices), Code: "too_many"})
	}
	items, err := s.reader.Latest(ctx, req.TenantID, devices, domain.MaxLatestDevices)
	if err != nil {
		return port.GetLatestReadingsResponse{}, err
	}
	return port.GetLatestReadingsResponse{Items: items}, nil
}
