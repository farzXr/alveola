// Package deviceusage — проекция закреплённых устройств организации в схеме
// tenants (R2.5.5; 06-data-contracts.md, раздел 2, «Цикл вызовов при
// выделении»): её ведёт подписчик device.binding.changed, а отчёт об
// использовании (FR-11) и число устройств площадки (Site.device_count)
// считаются по ней без вызова Device Identity. Запрет удаления непустой
// площадки (FR-59) остаётся синхронным опросом порта.
//
// Строка — устройство в организации. Смена привязки пишется в строку
// организации до смены (отвязано) и в строку организации после неё
// (привязано, с площадкой). Порядок изменений одного устройства задаёт
// пара (номер привязки, момент): изменение не старше записанного не
// применяется, поэтому повтор и опоздавшее событие итог не меняют.
package deviceusage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/pg"
)

// Change — состояние устройства в одной организации после смены привязки.
type Change struct {
	DeviceID uuid.UUID
	// Bound — устройство закреплено за организацией.
	Bound bool
	// SiteID — площадка закреплённого устройства; uuid.Nil — без площадки.
	SiteID     uuid.UUID
	Generation int64
	ChangedAt  time.Time
}

// Repository — хранилище проекции (реализация —
// internal/tenant/adapter/repo.DeviceUsageRepo).
type Repository interface {
	// Apply записывает изменение устройства организации контекста
	// транзакции, если оно не старше записанного. Нарушение внешнего ключа
	// на организацию — ErrNoTenant.
	Apply(ctx context.Context, tx pgx.Tx, c Change) error
	// Usage — закреплённые устройства организации контекста: всего и по
	// площадкам sites (площадки без устройств в ответе отсутствуют).
	Usage(ctx context.Context, tx pgx.Tx, sites []uuid.UUID) (bound int, bySite map[uuid.UUID]int, err error)
}

// ErrNoTenant — организации нет: её данные удалены (R1.5), а событие
// пришло после удаления.
var ErrNoTenant = errors.New("tenant: организации проекции устройств нет")

// Projection — проекция устройств.
type Projection struct {
	pool *pg.Pool
	repo Repository
}

// New возвращает проекцию.
func New(pool *pg.Pool, repo Repository) *Projection { return &Projection{pool: pool, repo: repo} }

// Apply применяет изменение устройства в организации tenantID. Событие
// организации, данные которой уже удалены, отбрасывается.
func (p *Projection) Apply(ctx context.Context, tenantID uuid.UUID, c Change) error {
	err := p.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error { return p.repo.Apply(ctx, tx, c) })
	if errors.Is(err, ErrNoTenant) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("tenant: проекция устройств: %w", err)
	}
	return nil
}

// CountDevices — закреплённые устройства для отчёта об использовании и
// числа устройств площадок (quota.Devices, sites.DeviceCounter): из
// проекции, а не вызовом Device Identity.
func (p *Projection) CountDevices(ctx context.Context, req deviceport.CountDevicesRequest) (deviceport.CountDevicesResponse, error) {
	if req.TenantID == uuid.Nil {
		return deviceport.CountDevicesResponse{}, apperr.Wrap(apperr.Invalid, errors.New("tenant: организация не задана"))
	}
	var (
		bound  int
		bySite map[uuid.UUID]int
	)
	err := p.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		bound, bySite, err = p.repo.Usage(ctx, tx, req.SiteIDs)
		return err
	})
	if err != nil {
		return deviceport.CountDevicesResponse{}, fmt.Errorf("tenant: занятое устройствами: %w", err)
	}
	out := deviceport.CountDevicesResponse{BoundCount: clamp(bound)}
	if len(req.SiteIDs) > 0 {
		out.SiteCounts = make(map[uuid.UUID]int32, len(req.SiteIDs))
		for _, id := range req.SiteIDs {
			out.SiteCounts[id] = clamp(bySite[id])
		}
	}
	return out, nil
}

func clamp(n int) int32 {
	return int32(min(n, 1<<31-1)) // #nosec G115 -- ограничено сверху
}
