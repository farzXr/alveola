// Package validate — разрешение устройства в организацию для конвейера
// приёма (C4 L4 10f/10-device-validator-service.puml;
// device_identity.proto, ResolveDevice).
//
// Пакетный вариант (ValidateDevices, 10f/10) появится вместе с пакетным
// разрешением в конвейере приёма (R0.6.3): подписчик MQTT R0.3.4
// разрешает сообщения по одному.
package validate

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/domain"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/pg"
)

// Repository — чтение минимума сведений об устройстве для разрешения
// (исходящий порт; реализация — internal/device/identity/adapter/repo).
// Отдельный порт, а не метод общего хранилища: он работает под отдельной
// ролью базы (10f/13-device-repository.puml, ValidationRepository).
type Repository interface {
	// Head возвращает колонки строки И-4 устройства id;
	// domain.ErrDeviceNotFound, если его нет.
	Head(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Head, error)
}

// Service — разрешение устройства.
type Service struct {
	pool *pg.Pool
	repo Repository
}

// New возвращает сервис.
func New(pool *pg.Pool, repo Repository) *Service {
	return &Service{pool: pool, repo: repo}
}

// ResolveDevice разрешает устройство req.DeviceID в организацию.
//
// Отказ (устройство неизвестно, не привязано, организация
// приостановлена) — не ошибка: Valid = false и причина в Failure.
// Ошибка — только недоступность реестра: её вызывающий повторяет, а не
// отправляет сообщение в очередь неразобранных (06-data-contracts.md,
// раздел 3.8: DOWNSTREAM_UNAVAILABLE — не DLQ).
func (s *Service) ResolveDevice(ctx context.Context, req port.ResolveDeviceRequest) (port.ResolveDeviceResponse, error) {
	if req.DeviceID == uuid.Nil {
		return port.ResolveDeviceResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/device_id", Detail: "идентификатор устройства не задан", Code: "required",
		})
	}
	var head *domain.Head
	// И-4 tenant-isolation.md: разрешение device_id → tenant_id без
	// контекста организации — её здесь и определяют.
	err := s.pool.InSystemTx(ctx, pg.RoleValidator, func(tx pgx.Tx) error {
		h, err := s.repo.Head(ctx, tx, req.DeviceID)
		if errors.Is(err, domain.ErrDeviceNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		head = &h
		return nil
	})
	if err != nil {
		return port.ResolveDeviceResponse{}, apperr.Wrap(apperr.Unavailable,
			fmt.Errorf("device: разрешение устройства: %w", err))
	}
	r := domain.Resolve(head)
	return port.ResolveDeviceResponse{
		Valid:             r.Valid,
		TenantID:          r.TenantID,
		SiteID:            r.SiteID,
		RetentionDays:     r.RetentionDays,
		BindingGeneration: r.BindingGeneration,
		Failure:           r.Failure,
		CacheTTLSeconds:   int32(r.CacheTTL.Seconds()),
	}, nil
}
