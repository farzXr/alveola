// Package relations — сверка отношений модуля device/identity с движком
// авторизации (transactional-outbox.puml, «Реконсиляция»; R1.3.4; риск
// R-4): организация и площадка привязанных устройств devices.devices —
// источник истины отношений device:D#organization и device:D#site.
// Устройство, которого нет среди привязанных, отношений иметь не должно.
// Исправления — записями RELATION в devices.outbox, как у модуля tenant
// (internal/tenant/app/relations).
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
)

// CheckName — имя сверки (то же, что у модуля tenant: одна метка
// check="authz_relation" на все отношения движка).
const CheckName = "authz_relation"

// Outbox — исходящая таблица модуля device/identity.
const Outbox = outbox.Table("devices")

// Placement — организация и площадка (uuid.Nil — нераспределённое)
// привязанного устройства.
type Placement struct {
	DeviceID uuid.UUID
	TenantID uuid.UUID
	SiteID   uuid.UUID
}

// Devices — размещение привязанных устройств (DeviceRepo.Placements, роль
// alveola_liveness_seeder, И-8).
type Devices interface {
	Placements(ctx context.Context, tx pgx.Tx) ([]Placement, error)
}

// Graph — фактическое состояние отношений в движке (graph.Reader).
type Graph interface {
	Read(ctx context.Context, entityType string) ([]relation.Tuple, error)
}

// Check — сверка отношений устройств.
type Check struct {
	pool    *pg.Pool
	devices Devices
	graph   Graph
	writer  *relation.Writer
	logger  *slog.Logger
}

// New возвращает сверку; writer — запись отношений в devices.outbox.
func New(pool *pg.Pool, devices Devices, graph Graph, writer *relation.Writer, logger *slog.Logger) *Check {
	return &Check{pool: pool, devices: devices, graph: graph, writer: writer, logger: logger}
}

// Run — outbox.Check.Run. Порядок чтения — движок, таблица, ключи с
// неопубликованными записями (обоснование — internal/tenant/app/relations).
func (c *Check) Run(ctx context.Context) (int, error) {
	tuples, err := c.graph.Read(ctx, string(authz.ResourceDevice))
	if err != nil {
		return 0, fmt.Errorf("device: отношения движка: %w", err)
	}
	actual := relation.State{}
	for _, t := range tuples {
		actual.Add(keyOf(t), t)
	}
	var placements []Placement
	// И-8 tenant-isolation.md: организация и площадка привязанных
	// устройств для сверки отношений движка авторизации.
	err = c.pool.InSystemTx(ctx, pg.RoleLivenessSeeder, func(tx pgx.Tx) (err error) {
		placements, err = c.devices.Placements(ctx, tx)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("device: размещение устройств: %w", err)
	}
	desired := relation.State{}
	for _, p := range placements {
		dev := relation.Entity{Type: string(authz.ResourceDevice), ID: p.DeviceID.String()}
		desired.Add(relation.DeviceOrganizationKey(p.DeviceID), relation.Tuple{Entity: dev, Relation: relation.RelOrganization,
			Subject: relation.Subject{Type: string(authz.ResourceOrganization), ID: p.TenantID.String()}})
		if p.SiteID != uuid.Nil {
			desired.Add(relation.DeviceSiteKey(p.DeviceID), relation.Tuple{Entity: dev, Relation: relation.RelSite,
				Subject: relation.Subject{Type: string(authz.ResourceSite), ID: p.SiteID.String()}})
		}
	}
	pending, err := outbox.PendingKeys(ctx, c.pool, Outbox, outbox.KindRelation, pg.RoleDevicesPublisher)
	if err != nil {
		return 0, err
	}
	// Организация устройства по движку — для исправления ячеек устройства,
	// которого нет среди привязанных: запись outbox несёт организацию.
	engineTenant := map[string]string{}
	for _, t := range tuples {
		if t.Relation == relation.RelOrganization {
			engineTenant[t.Entity.ID] = t.Subject.ID
		}
	}
	drifts := relation.Compare(desired, actual, pending)
	var errs []error
	for _, d := range drifts {
		if err := c.correct(ctx, d, desired, engineTenant); err != nil {
			errs = append(errs, err)
		}
	}
	return len(drifts), errors.Join(errs...)
}

// keyOf — ячейка фактического кортежа устройства.
func keyOf(t relation.Tuple) string {
	id, err := uuid.Parse(t.Entity.ID)
	if err != nil {
		return "invalid:" + t.String()
	}
	switch t.Relation {
	case relation.RelOrganization:
		return relation.DeviceOrganizationKey(id)
	case relation.RelSite:
		return relation.DeviceSiteKey(id)
	default:
		return "invalid:" + t.String()
	}
}

// correct записывает желаемое состояние ячейки: удаление отношения
// ячейки и, если источник истины его содержит, запись нужного кортежа.
func (c *Check) correct(ctx context.Context, d relation.Drift, desired relation.State, engineTenant map[string]string) error {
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
	// Организация записи outbox: по таблице (организация устройства), иначе
	// — по движку; без неё запись в devices.outbox не пропустит политика.
	tenantText := engineTenant[sample.Entity.ID]
	if id, err := uuid.Parse(sample.Entity.ID); err == nil {
		if org := desired[relation.DeviceOrganizationKey(id)]; len(org) > 0 {
			tenantText = org[0].Subject.ID
		}
	}
	tenant, err := uuid.Parse(tenantText)
	if err != nil {
		return fmt.Errorf("device: расхождение %s без организации: исправляется вручную (плейбук 4.16)", d.Key)
	}
	ch := relation.Change{Delete: &relation.Filter{EntityType: string(authz.ResourceDevice),
		EntityIDs: []string{sample.Entity.ID}, Relation: sample.Relation}}
	priority := relation.PriorityRevoke
	if len(d.Desired) > 0 {
		w := d.Desired[0]
		ch.Write = &w
		if !d.Wider() {
			priority = relation.PriorityGrant
		}
	}
	return c.pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
		return c.writer.Enqueue(ctx, tx, tenant, d.Key, priority, ch)
	})
}

func tupleStrings(ts []relation.Tuple) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.String())
	}
	return out
}
