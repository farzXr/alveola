// Package trial — окончание пробного периода (FR-42, US-215; R0.4.4):
// периодическое задание переводит организации с истёкшим пробным
// периодом в «ожидает оплаты» (14-pricing-model.md, раздел 3.1).
package trial

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/app/tenants"
	"alveola/internal/tenant/domain"
)

// Scanner — перебор реестра организаций под ролью
// alveola_tenant_scanner (исходящий порт; реализация —
// internal/tenant/adapter/repo.TenantRepo).
type Scanner interface {
	// ExpiredTrials — организации на пробном периоде, окончившемся к now,
	// не больше limit, в порядке окончания.
	ExpiredTrials(ctx context.Context, tx pgx.Tx, now time.Time, limit int) ([]uuid.UUID, error)
}

// Service — окончание пробного периода.
type Service struct {
	pool    *pg.Pool
	scanner Scanner
	repo    tenants.Repository
	events  msgbus.Publisher
	clock   clock.Clock
	logger  *slog.Logger
}

// New возвращает сервис.
func New(pool *pg.Pool, scanner Scanner, repo tenants.Repository, events msgbus.Publisher, clk clock.Clock, logger *slog.Logger) *Service {
	return &Service{pool: pool, scanner: scanner, repo: repo, events: events, clock: clk, logger: logger}
}

// batch — организаций за один проход перебора: при массовом окончании
// пробного периода транзакция чтения реестра не растёт без предела.
const batch = 500

// ExpireTrials переводит организации с истёкшим пробным периодом в
// PENDING_PAYMENT и возвращает их число.
//
// Перебор — под ролью alveola_tenant_scanner (И-6): роль только читает
// четыре колонки реестра. Сам переход каждой организации — в её
// собственной транзакции с контекстом (InTenantTx), под общей политикой:
// статус перечитывается и проверяется там же, поэтому повторный и
// параллельный прогон (смена лидера river) организацию дважды не
// переводит. Отказ по одной организации не останавливает остальные —
// задание вернёт ошибку, и river повторит его.
func (s *Service) ExpireTrials(ctx context.Context) (int, error) {
	now := s.clock.Now()
	var (
		done int
		errs []error
		seen = map[uuid.UUID]bool{}
	)
	for {
		var ids []uuid.UUID
		// И-6 tenant-isolation.md: перебор организаций заданием окончания
		// пробного периода.
		err := s.pool.InSystemTx(ctx, pg.RoleTenantScanner, func(tx pgx.Tx) (err error) {
			ids, err = s.scanner.ExpiredTrials(ctx, tx, now, batch)
			return err
		})
		if err != nil {
			return done, fmt.Errorf("tenant: перебор пробных периодов: %w", err)
		}
		fresh := 0
		for _, id := range ids {
			if seen[id] {
				continue // не переведена в прошлом проходе (ошибка) — не повторять в этом
			}
			seen[id], fresh = true, fresh+1
			changed, err := s.expire(ctx, id, now)
			if err != nil {
				s.logger.ErrorContext(ctx, "пробный период организации не завершён", "tenant_id", id, "err", err)
				errs = append(errs, err)
				continue
			}
			if changed {
				done++
			}
		}
		if len(ids) < batch || fresh == 0 {
			return done, errors.Join(errs...)
		}
	}
}

// expire — переход одной организации в её транзакции; событие
// tenant.status.changed — в той же транзакции.
func (s *Service) expire(ctx context.Context, id uuid.UUID, now time.Time) (bool, error) {
	var changed bool
	err := s.pool.InTenantTx(ctx, id, func(tx pgx.Tx) error {
		t, err := s.repo.Current(ctx, tx)
		if err != nil {
			return err
		}
		previous := t.Status
		if changed = t.ExpireTrial(now); !changed {
			return nil
		}
		if err := s.repo.UpdateStatus(ctx, tx, t); err != nil {
			return err
		}
		return tenants.PublishStatusChanged(ctx, tx, s.events, t, previous, now)
	})
	if errors.Is(err, domain.ErrTenantNotFound) {
		return false, nil
	}
	return changed, err
}
