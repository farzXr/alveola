// Package validate — разрешение устройства в организацию для конвейера
// приёма (C4 L4 10f/10-device-validator-service.puml;
// device_identity.proto, ResolveDevice).
//
// Пакетный вариант ValidateDevices (10f/10) — ResolveDevices (R2.5.3,
// G2-5): конвейер приёма разрешает промахи кэша одной выборки из Kafka одним
// сетевым вызовом.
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
	// Heads — Head для каждого из ids; неизвестных в ответе нет.
	Heads(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) (map[uuid.UUID]domain.Head, error)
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
	return response(domain.Resolve(head)), nil
}

// ResolveDevices — ResolveDevice для каждого устройства запроса одной
// транзакцией; ответы — в порядке запроса. Больше port.MaxResolveDevices
// и пустой идентификатор — ошибка запроса целиком.
func (s *Service) ResolveDevices(ctx context.Context, req port.ResolveDevicesRequest) (port.ResolveDevicesResponse, error) {
	if len(req.Devices) > port.MaxResolveDevices {
		return port.ResolveDevicesResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/devices", Detail: fmt.Sprintf("не больше %d устройств", port.MaxResolveDevices), Code: "max_items",
		})
	}
	ids := make([]uuid.UUID, 0, len(req.Devices))
	for i, d := range req.Devices {
		if d.DeviceID == uuid.Nil {
			return port.ResolveDevicesResponse{}, apperr.InvalidInput(apperr.Violation{
				Pointer: fmt.Sprintf("/devices/%d/device_id", i), Detail: "идентификатор устройства не задан", Code: "required",
			})
		}
		ids = append(ids, d.DeviceID)
	}
	out := port.ResolveDevicesResponse{Results: make([]port.ResolveDeviceResponse, 0, len(ids))}
	if len(ids) == 0 {
		return out, nil
	}
	var heads map[uuid.UUID]domain.Head
	err := s.pool.InSystemTx(ctx, pg.RoleValidator, func(tx pgx.Tx) error {
		var err error
		heads, err = s.repo.Heads(ctx, tx, ids)
		return err
	})
	if err != nil {
		return port.ResolveDevicesResponse{}, apperr.Wrap(apperr.Unavailable,
			fmt.Errorf("device: разрешение устройств: %w", err))
	}
	for _, id := range ids {
		var head *domain.Head
		if h, ok := heads[id]; ok {
			head = &h
		}
		out.Results = append(out.Results, response(domain.Resolve(head)))
	}
	return out, nil
}

func response(r domain.Resolution) port.ResolveDeviceResponse {
	return port.ResolveDeviceResponse{
		Valid:             r.Valid,
		TenantID:          r.TenantID,
		SiteID:            r.SiteID,
		RetentionDays:     r.RetentionDays,
		BindingGeneration: r.BindingGeneration,
		Failure:           r.Failure,
		CacheTTLSeconds:   int32(r.CacheTTL.Seconds()),
	}
}
