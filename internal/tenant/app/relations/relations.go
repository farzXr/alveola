// Package relations — сверка отношений модуля tenant с движком
// авторизации (transactional-outbox.puml, «Реконсиляция»; R1.3.4; риск
// R-4): роли участников tenants.users — источник истины отношений
// organization:T#<роль>@user:U, площадки tenants.sites — отношений
// site:S#organization@organization:T (R1.3.5), роли на площадках
// tenants.user_site_roles — отношений site:S#<роль>@user:U (R1.3.6) в Permify
// (06-data-contracts.md, раздел 4.1.1: «PostgreSQL → outbox → движок, и
// никогда обратно»).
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

// Sites — все площадки организации контекста, включая архивированные
// (SiteRepo.All, R1.3.5).
type Sites interface {
	All(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error)
}

// SiteRoles — роли активных участников на площадках организации
// контекста (SiteRoleRepo.All, R1.3.6).
type SiteRoles interface {
	All(ctx context.Context, tx pgx.Tx) ([]domain.SiteRoleGrant, error)
}

// Check — сверка ролей организации, площадок и ролей на площадках.
type Check struct {
	pool      *pg.Pool
	tenants   Tenants
	members   Members
	sites     Sites
	siteRoles SiteRoles
	graph     Graph
	writer    *relation.Writer
	logger    *slog.Logger
}

// New возвращает сверку; writer — запись отношений в tenants.outbox.
func New(pool *pg.Pool, tenants Tenants, members Members, sites Sites, siteRoles SiteRoles, graph Graph,
	writer *relation.Writer, logger *slog.Logger) *Check {
	return &Check{pool: pool, tenants: tenants, members: members, sites: sites, siteRoles: siteRoles, graph: graph,
		writer: writer, logger: logger}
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
	actual := relation.State{}
	// owners — организация каждой площадки: исправление роли на площадке
	// пишется в outbox этой организации, а в кортеже роли её нет. Источник
	// — таблицы (все площадки, включая архивированные) и, для площадок,
	// которых в таблицах уже нет, фактический кортеж site:S#organization.
	owners := map[string]uuid.UUID{}
	for _, entity := range []authz.ResourceType{authz.ResourceOrganization, authz.ResourceSite} {
		tuples, err := c.graph.Read(ctx, string(entity))
		if err != nil {
			return 0, fmt.Errorf("tenant: отношения движка: %w", err)
		}
		for _, t := range tuples {
			actual.Add(keyOf(t), t)
			if t.Entity.Type == string(authz.ResourceSite) && t.Relation == relation.RelOrganization {
				if org, err := uuid.Parse(t.Subject.ID); err == nil {
					owners[t.Entity.ID] = org
				}
			}
		}
	}
	desired, err := c.desired(ctx, owners)
	if err != nil {
		return 0, err
	}
	pending, err := outbox.PendingKeys(ctx, c.pool, Outbox, outbox.KindRelation, pg.RoleTenantsPublisher)
	if err != nil {
		return 0, err
	}
	drifts := relation.Compare(desired, actual, pending)
	var errs []error
	for _, d := range drifts {
		if err := c.correct(ctx, d, owners); err != nil {
			errs = append(errs, err)
		}
	}
	return len(drifts), errors.Join(errs...)
}

// desired — желаемое состояние: роли активных участников, площадки и роли
// на площадках всех организаций. owners дополняется организациями
// площадок из таблиц.
func (c *Check) desired(ctx context.Context, owners map[string]uuid.UUID) (relation.State, error) {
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
			var (
				roles  map[uuid.UUID]domain.OrgRole
				sites  []uuid.UUID
				grants []domain.SiteRoleGrant
			)
			err := c.pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) (err error) {
				if roles, err = c.members.ActiveRoles(ctx, tx); err != nil {
					return err
				}
				if sites, err = c.sites.All(ctx, tx); err != nil {
					return err
				}
				grants, err = c.siteRoles.All(ctx, tx)
				return err
			})
			if err != nil {
				return nil, fmt.Errorf("tenant: роли и площадки %s: %w", tenant, err)
			}
			for user, role := range roles {
				state.Add(relation.OrgRoleKey(tenant, user), roleTuple(tenant, user, role))
			}
			for _, site := range sites {
				owners[site.String()] = tenant
				state.Add(relation.SiteOrganizationKey(site), relation.Tuple{
					Entity:   relation.Entity{Type: string(authz.ResourceSite), ID: site.String()},
					Relation: relation.RelOrganization,
					Subject:  relation.Subject{Type: string(authz.ResourceOrganization), ID: tenant.String()},
				})
			}
			for _, g := range grants {
				state.Add(relation.SiteRoleKey(g.SiteID, g.UserID), relation.Tuple{
					Entity:   relation.Entity{Type: string(authz.ResourceSite), ID: g.SiteID.String()},
					Relation: relation.SiteRelation(authz.SiteRole(g.Role)),
					Subject:  relation.Subject{Type: relation.TypeUser, ID: g.UserID.String()},
				})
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

// keyOf — ячейка фактического кортежа: роль organization:T#<роль>@user:U,
// организация площадки site:S#organization либо роль на площадке
// site:S#<роль>@user:U (R1.3.6). Кортеж, которого модуль не порождал,
// получает собственную ячейку и попадает в расхождения как «лишний».
func keyOf(t relation.Tuple) string {
	entity, err1 := uuid.Parse(t.Entity.ID)
	subject, err2 := uuid.Parse(t.Subject.ID)
	switch {
	case err1 != nil || err2 != nil:
		return "invalid:" + t.String()
	case t.Entity.Type == string(authz.ResourceOrganization) && t.Subject.Type == relation.TypeUser:
		return relation.OrgRoleKey(entity, subject)
	case t.Entity.Type == string(authz.ResourceSite) && t.Relation == relation.RelOrganization:
		return relation.SiteOrganizationKey(entity)
	case t.Entity.Type == string(authz.ResourceSite) && t.Subject.Type == relation.TypeUser:
		return relation.SiteRoleKey(entity, subject)
	default:
		return "invalid:" + t.String()
	}
}

// correct записывает желаемое состояние ячейки d. Лишний кортеж — права
// шире фактических — удаляется с приоритетом отзыва (сужение прав при
// расхождении, 13-runbook.md, плейбук 4.16: «устранять немедленно»).
func (c *Check) correct(ctx context.Context, d relation.Drift, owners map[string]uuid.UUID) error {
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
	// Организация записи outbox: у роли организации — сущность кортежа, у
	// площадки — субъект (организация площадки), у роли на площадке —
	// организация этой площадки (owners). Удаление роли — всех отношений
	// пользователя с сущностью, как у записей модуля.
	orgID, ch := sample.Entity.ID, relation.Change{Delete: &relation.Filter{EntityType: sample.Entity.Type,
		EntityIDs: []string{sample.Entity.ID}, SubjectType: sample.Subject.Type, SubjectIDs: []string{sample.Subject.ID}}}
	switch {
	case sample.Entity.Type == string(authz.ResourceSite) && sample.Relation == relation.RelOrganization:
		orgID = sample.Subject.ID
		ch.Delete = &relation.Filter{EntityType: sample.Entity.Type, EntityIDs: []string{sample.Entity.ID},
			Relation: sample.Relation}
	case sample.Entity.Type == string(authz.ResourceSite):
		orgID = ""
		if org, ok := owners[sample.Entity.ID]; ok {
			orgID = org.String()
		}
	}
	tenant, err := uuid.Parse(orgID)
	if err != nil {
		return fmt.Errorf("tenant: расхождение %s без организации: исправляется вручную (плейбук 4.16)", d.Key)
	}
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
