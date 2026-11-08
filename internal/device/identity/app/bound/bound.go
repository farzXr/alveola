// Package bound — привязанные устройства всех организаций постранично
// (port.BoundDevices, R2.5.5): засев индекса обхода Device Runtime. До
// R2.5.5 Device Runtime читал devices.devices сам под ролью
// alveola_liveness_seeder (строка И-8 реестра служебных доступов, раздел
// 5.1 tenant-isolation.md, межсхемное чтение); теперь роль — у владельца
// схемы, а Device Runtime получает перечень через порт.
package bound

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/pg"
)

// Размер страницы: 0 — по умолчанию, больше предела — предел
// (alveola.common.v1.PageRequest).
const (
	defaultLimit = 50
	maxLimit     = 200
)

// Repository — страница привязанных устройств
// (internal/device/identity/adapter/repo.DeviceRepo).
type Repository interface {
	// BoundPage — привязанные устройства с device_id больше after в
	// порядке device_id, не больше limit; под ролью alveola_liveness_seeder.
	BoundPage(ctx context.Context, tx pgx.Tx, after uuid.UUID, limit int) ([]port.BoundDevice, error)
}

// Service — port.BoundDevices.
type Service struct {
	pool *pg.Pool
	repo Repository
}

var _ port.BoundDevices = (*Service)(nil)

// New возвращает сервис.
func New(pool *pg.Pool, repo Repository) *Service { return &Service{pool: pool, repo: repo} }

// ListBoundDevices — port.BoundDevices.
func (s *Service) ListBoundDevices(ctx context.Context, req port.ListBoundDevicesRequest) (port.ListBoundDevicesResponse, error) {
	var after uuid.UUID
	if req.Page.Cursor != "" {
		id, err := uuid.Parse(req.Page.Cursor)
		if err != nil {
			return port.ListBoundDevicesResponse{}, apperr.Wrap(apperr.Invalid, fmt.Errorf("device: курсор: %w", err))
		}
		after = id
	}
	limit := int(req.Page.Limit)
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	var page []port.BoundDevice
	// И-8 tenant-isolation.md: засев индекса обхода — привязанные
	// устройства всех организаций, идентификаторы.
	err := s.pool.InSystemTx(ctx, pg.RoleLivenessSeeder, func(tx pgx.Tx) (err error) {
		page, err = s.repo.BoundPage(ctx, tx, after, limit+1)
		return err
	})
	if err != nil {
		return port.ListBoundDevicesResponse{}, fmt.Errorf("device: привязанные устройства: %w", err)
	}
	out := port.ListBoundDevicesResponse{Devices: page}
	if len(page) > limit {
		out.Devices = page[:limit]
		out.Page.NextCursor = page[limit-1].DeviceID.String()
	}
	return out, nil
}
