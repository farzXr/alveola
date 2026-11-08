// Package ruleusage — проекция правил организации в схеме tenants (R2.5.4;
// 06-data-contracts.md, раздел 2, «Цикл вызовов при выделении», и раздел
// 3.7f): её ведёт подписчик rules.changed, а отчёт об использовании
// считает по ней занятое правилами (FR-11) без вызова Monitoring & Rules.
//
// Удаление необратимо: идентификатор правила не переиспользуется, поэтому
// отметка удаления не снимается ни повтором, ни опоздавшим событием
// создания. Устройство правила не меняется после создания, и событие
// удаления, которое его не несёт, сохраняет записанное. Поэтому порядок
// событий одного правила на результат не влияет.
package ruleusage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/pg"
)

// Change — изменение правила из события.
type Change struct {
	RuleID uuid.UUID
	// DeviceID — устройство правила устройства; uuid.Nil — правило
	// площадки или событие без устройства (удаление).
	DeviceID  uuid.UUID
	Deleted   bool
	ChangedAt time.Time
}

// Repository — хранилище проекции (реализация —
// internal/tenant/adapter/repo.RuleUsageRepo).
type Repository interface {
	// Apply записывает изменение правила организации контекста
	// транзакции. Нарушение внешнего ключа на организацию — ErrNoTenant.
	Apply(ctx context.Context, tx pgx.Tx, c Change) error
	// Usage — правила организации контекста: всего и наибольшее число на
	// одном устройстве; удалённые не считаются.
	Usage(ctx context.Context, tx pgx.Tx) (total, maxPerDevice int, err error)
}

// ErrNoTenant — организации нет: её данные удалены (R1.5), а событие
// пришло после удаления.
var ErrNoTenant = errors.New("tenant: организации проекции правил нет")

// Projection — проекция правил.
type Projection struct {
	pool *pg.Pool
	repo Repository
}

// New возвращает проекцию.
func New(pool *pg.Pool, repo Repository) *Projection { return &Projection{pool: pool, repo: repo} }

// Apply применяет изменение правила организации tenantID. Событие
// организации, данные которой уже удалены, отбрасывается: поздняя доставка
// не должна вернуть строки удалённой организации.
func (p *Projection) Apply(ctx context.Context, tenantID uuid.UUID, c Change) error {
	err := p.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error { return p.repo.Apply(ctx, tx, c) })
	if errors.Is(err, ErrNoTenant) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("tenant: проекция правил: %w", err)
	}
	return nil
}

// CountRules — занятое правилами для отчёта об использовании (quota.Rules):
// из проекции, а не вызовом Monitoring & Rules.
func (p *Projection) CountRules(ctx context.Context, req monitoringport.CountRulesRequest) (monitoringport.CountRulesResponse, error) {
	if req.TenantID == uuid.Nil {
		return monitoringport.CountRulesResponse{}, apperr.Wrap(apperr.Invalid, errors.New("tenant: организация не задана"))
	}
	var total, maxPerDevice int
	err := p.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		total, maxPerDevice, err = p.repo.Usage(ctx, tx)
		return err
	})
	if err != nil {
		return monitoringport.CountRulesResponse{}, fmt.Errorf("tenant: занятое правилами: %w", err)
	}
	return monitoringport.CountRulesResponse{
		TotalRuleCount:         int32(min(total, 1<<31-1)),        // #nosec G115 -- ограничено сверху
		MaxRulesOnSingleDevice: int32(min(maxPerDevice, 1<<31-1)), // #nosec G115 -- ограничено сверху
	}, nil
}
