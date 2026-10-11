// Package relations — сверка отношений модуля tenant с движком
// авторизации (transactional-outbox.puml, «Реконсиляция»; R1.3.4; риск
// R-4): роли участников tenants.users — источник истины отношений
// organization:T#<роль>@user:U в Permify (06-data-contracts.md, раздел
// 4.1.1: «PostgreSQL → outbox → движок, и никогда обратно»).
//
// Сверка — страховка от расхождения, внесённого мимо outbox (ручное
// вмешательство в движок, правка таблицы в обход модуля, потеря тома
// Permify): outbox гарантирует доставку записанного, но не защищает от
// этого. Каждое расхождение исправляется записью RELATION через тот же
// outbox — желаемым состоянием ячейки, а не приращением, поэтому две
// одновременные сверки дают тот же итог.
package relations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/domain"
)

// CheckName — имя сверки: метка check метрики alveola_outbox_drift_total
// (07-slo-catalog.md, раздел 5; оповещение AL-AUTHZ-DRIFT).
const CheckName = "authz_relation"

// Graph — фактическое состояние отношений в движке (graph.Reader).
type Graph interface {
	Read(ctx context.Context, entityType string) ([]relation.Tuple, error)
}

// Tenants — перебор организаций (TenantRepo.TenantIDs, роль
// alveola_tenant_scanner, И-6).
type Tenants interface {
	TenantIDs(ctx context.Context, tx pgx.Tx, after uuid.UUID, limit int) ([]uuid.UUID, error)
}

// Members — роли активных участников организации контекста
// (MemberRepo.ActiveRoles).
type Members interface {
	ActiveRoles(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]domain.OrgRole, error)
}

// Check — сверка ролей организации.
type Check struct {
	pool    *pg.Pool
	tenants Tenants
	members Members
	graph   Graph
	writer  *relation.Writer
	logger  *slog.Logger
}

// New возвращает сверку; writer — запись отношений в tenants.outbox.
func New(pool *pg.Pool, tenants Tenants, members Members, graph Graph, writer *relation.Writer, logger *slog.Logger) *Check {
	return &Check{pool: pool, tenants: tenants, members: members, graph: graph, writer: writer, logger: logger}
}

// Outbox — исходящая таблица модуля tenant.
const Outbox = outbox.Table("tenants")

// pageSize — организаций за одну транзакцию перебора.
const pageSize = 500

// Run — outbox.Check.Run: число расхождений, по каждому — исправляющая
// запись.
//
// Порядок чтения существен: сначала движок, затем таблицы, затем ключи с
// неопубликованными записями. Изменение, зафиксированное между первыми
// двумя чтениями, видно в таблицах и не видно в движке — и его ключ к
// третьему чтению либо ещё в очереди (пропускается), либо уже
// опубликован, и исправление лишь повторяет его (идемпотентно). В
// обратном порядке выдача, опубликованная между чтениями, выглядела бы
// «лишним» кортежем, и сверка отозвала бы законную роль.
func (c *Check) Run(ctx context.Context) (int, error) {
	tuples, err := c.graph.Read(ctx, string(authz.ResourceOrganization))
	if err != nil {
		return 0, fmt.Errorf("tenant: отношения движка: %w", err)
	}
	actual := relation.State{}
	for _, t := range tuples {
		actual.Add(keyOf(t), t)
	}
	desired, err := c.desired(ctx)
	if err != nil {
		return 0, err
	}
	pending, err := outbox.PendingKeys(ctx, c.pool, Outbox, outbox.KindRelation)
	if err != nil {
		return 0, err
	}
	drifts := relation.Compare(desired, actual, pending)
	var errs []error
	for _, d := range drifts {
		if err := c.correct(ctx, d); err != nil {
			errs = append(errs, err)
		}
	}
	return len(drifts), errors.Join(errs...)
}

// desired — желаемое состояние: роли активных участников всех
// организаций.
func (c *Check) desired(ctx context.Context) (relation.State, error) {
	state := relation.State{}
	after := uuid.Nil
	for {
		var ids []uuid.UUID
		// И-6 tenant-isolation.md: перебор организаций сверкой отношений.
		err := c.pool.InSystemTx(ctx, pg.RoleTenantScanner, func(tx pgx.Tx) (err error) {
			ids, err = c.tenants.TenantIDs(ctx, tx, after, pageSize)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("tenant: перебор организаций: %w", err)
		}
		for _, tenant := range ids {
			var roles map[uuid.UUID]domain.OrgRole
			err := c.pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) (err error) {
				roles, err = c.members.ActiveRoles(ctx, tx)
				return err
			})
			if err != nil {
				return nil, fmt.Errorf("tenant: роли участников %s: %w", tenant, err)
			}
			for user, role := range roles {
				state.Add(relation.OrgRoleKey(tenant, user), roleTuple(tenant, user, role))
			}
		}
		if len(ids) < pageSize {
			return state, nil
		}
		after = ids[len(ids)-1]
	}
}

func roleTuple(tenant, user uuid.UUID, role domain.OrgRole) relation.Tuple {
	return relation.Tuple{
		Entity:   relation.Entity{Type: string(authz.ResourceOrganization), ID: tenant.String()},
		Relation: relation.OrgRelation(authz.OrgRole(role)),
		Subject:  relation.Subject{Type: relation.TypeUser, ID: user.String()},
	}
}

// keyOf — ячейка фактического кортежа organization:T#<роль>@user:U.
// Кортеж, идентификаторы которого не порождал модуль, получает
// собственную ячейку и попадает в расхождения как «лишний».
func keyOf(t relation.Tuple) string {
	tenant, err1 := uuid.Parse(t.Entity.ID)
	user, err2 := uuid.Parse(t.Subject.ID)
	if err1 != nil || err2 != nil || t.Subject.Type != relation.TypeUser {
		return "invalid:" + t.String()
	}
	return relation.OrgRoleKey(tenant, user)
}

// correct записывает желаемое состояние ячейки d. Лишний кортеж — права
// шире фактических — удаляется с приоритетом отзыва (сужение прав при
// расхождении, 13-runbook.md, плейбук 4.16: «устранять немедленно»).
func (c *Check) correct(ctx context.Context, d relation.Drift) error {
	direction := "уже"
	if d.Wider() {
		direction = "шире"
	}
	c.logger.WarnContext(ctx, "расхождение отношений с источником истины", "check", CheckName, "relation_key", d.Key,
		"engine_rights", direction, "desired", tupleStrings(d.Desired), "actual", tupleStrings(d.Actual))
	var sample relation.Tuple
	switch {
	case len(d.Desired) > 0:
		sample = d.Desired[0]
	case len(d.Actual) > 0:
		sample = d.Actual[0]
	}
	tenant, err := uuid.Parse(sample.Entity.ID)
	if err != nil {
		return fmt.Errorf("tenant: расхождение %s без организации: исправляется вручную (плейбук 4.16)", d.Key)
	}
	ch := relation.Change{Delete: &relation.Filter{EntityType: string(authz.ResourceOrganization),
		EntityIDs: []string{sample.Entity.ID}, SubjectType: sample.Subject.Type, SubjectIDs: []string{sample.Subject.ID}}}
	if len(d.Desired) > 0 {
		w := d.Desired[0]
		ch.Write = &w
	}
	return c.pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
		return c.writer.Enqueue(ctx, tx, tenant, d.Key, relation.PriorityRevoke, ch)
	})
}

func tupleStrings(ts []relation.Tuple) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.String())
	}
	return out
}
