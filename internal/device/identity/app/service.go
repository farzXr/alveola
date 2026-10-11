package app

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/app/validate"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/pg"
)

// Repository — хранилище устройств (реализация —
// internal/device/identity/adapter/repo.DeviceRepo): разрешение
// устройства и подсчёт привязанных.
type Repository interface {
	validate.Repository
	// CountBound — привязанные устройства организации контекста.
	CountBound(ctx context.Context, tx pgx.Tx) (int, error)
}

// Service реализует входящий порт port.DeviceRegistry внутри процесса
// (R0–R1; go-module-structure.md, раздел 2.1) и направляет вызов
// прикладному сервису, как компоненты на диаграммах 10f. На R2 тот же
// порт реализует gRPC-клиент.
type Service struct {
	validate *validate.Service
	pool     *pg.Pool
	repo     Repository
}

// New собирает сервис модуля.
func New(pool *pg.Pool, repo Repository) *Service {
	return &Service{validate: validate.New(pool, repo), pool: pool, repo: repo}
}

// ResolveDevice — port.DeviceRegistry.
func (s *Service) ResolveDevice(ctx context.Context, req port.ResolveDeviceRequest) (port.ResolveDeviceResponse, error) {
	return s.validate.ResolveDevice(ctx, req)
}

// CountDevices — port.DeviceRegistry (FR-11; R0.4.12): привязанные
// устройства в транзакции с контекстом организации — политика RLS
// devices.devices показывает только её строки, и чужая организация даёт
// ноль, а не чужое число.
func (s *Service) CountDevices(ctx context.Context, req port.CountDevicesRequest) (port.CountDevicesResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.CountDevicesResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
		})
	}
	var n int
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		n, err = s.repo.CountBound(ctx, tx)
		return err
	})
	if err != nil {
		return port.CountDevicesResponse{}, fmt.Errorf("device: число устройств: %w", err)
	}
	return port.CountDevicesResponse{BoundCount: int32(min(n, 1<<31-1))}, nil // #nosec G115 -- ограничено сверху
}

// Проверка на этапе компиляции.
var _ port.DeviceRegistry = (*Service)(nil)
