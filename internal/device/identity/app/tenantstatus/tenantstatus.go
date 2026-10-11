// Package tenantstatus — копия статуса организации у её устройств
// (devices.tenant_status; tenant-isolation.md, строка И-4 и раздел 5.1):
// конвейер приёма проверяет статус по ней, а не межсхемным запросом
// devices × tenants, невозможным после разделения сервисов на R2.
package tenantstatus

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/domain"
	"alveola/internal/platform/pg"
)

// Repository — устройства организации (исходящий порт; реализация —
// internal/device/identity/adapter/repo.DeviceRepo).
type Repository interface {
	// SetTenantStatus обновляет копию статуса организации контекста у
	// всех её устройств и возвращает число изменённых строк.
	SetTenantStatus(ctx context.Context, tx pgx.Tx, status domain.TenantStatus) (int64, error)
}

// Service — обновление копии статуса.
type Service struct {
	pool *pg.Pool
	repo Repository
}

// New возвращает сервис.
func New(pool *pg.Pool, repo Repository) *Service { return &Service{pool: pool, repo: repo} }

// UpdateTenantStatus — организация tenantID сменила статус (событие
// tenant.status.changed, R0.4.4). Транзакция — с контекстом организации:
// политика открывает ровно её устройства. Повтор безопасен — значение
// то же.
func (s *Service) UpdateTenantStatus(ctx context.Context, tenantID uuid.UUID, status domain.TenantStatus) (int64, error) {
	var n int64
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) (err error) {
		n, err = s.repo.SetTenantStatus(ctx, tx, status)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("device: статус организации у устройств: %w", err)
	}
	return n, nil
}
