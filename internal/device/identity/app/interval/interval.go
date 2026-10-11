// Package interval — запрошенный и подтверждённый интервал передачи
// показаний в карточке устройства (devices.requested_ и
// reported_telemetry_interval_sec; FR-19, US-309; R1.2.3). Значения
// меняет команда Device Runtime, а реестр хранит их как метаданные и
// изменяет по событию device.command.changed (device_runtime.proto,
// комментарий сервиса): запрошенное — при постановке, подтверждённое —
// по подтверждению устройства.
package interval

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/pg"
)

// Repository — устройства организации (исходящий порт; реализация —
// internal/device/identity/adapter/repo.DeviceRepo).
type Repository interface {
	// SetTelemetryInterval меняет запрошенное (requested ≠ nil) и/или
	// подтверждённое (reported ≠ nil) значение устройства организации
	// контекста; false — устройства в организации нет (отвязано).
	SetTelemetryInterval(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, requested, reported *int32) (bool, error)
}

// Service — интервал в карточке устройства.
type Service struct {
	pool *pg.Pool
	repo Repository
}

// New возвращает сервис.
func New(pool *pg.Pool, repo Repository) *Service { return &Service{pool: pool, repo: repo} }

// Apply записывает значения устройства организации tenantID. Устройство,
// отвязанное после постановки команды, — не ошибка: значения прежней
// организации ему больше не нужны.
func (s *Service) Apply(ctx context.Context, tenantID, deviceID uuid.UUID, requested, reported *int32) error {
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := s.repo.SetTelemetryInterval(ctx, tx, deviceID, requested, reported)
		return err
	})
	if err != nil {
		return fmt.Errorf("device: интервал передачи показаний: %w", err)
	}
	return nil
}
