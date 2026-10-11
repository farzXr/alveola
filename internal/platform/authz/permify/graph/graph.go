// Package graph — фактическое состояние отношений в Permify для сверки
// (transactional-outbox.puml, «Реконсиляция»; R1.3.4): все кортежи типа
// сущности в терминах relation, не привязанных к движку. Отдельный пакет
// по той же причине, что outboxsink: клиент permify нужен testkit, а
// relation зависит от outbox.
package graph

import (
	"context"

	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/authz/relation"
)

// Reader читает кортежи из Permify.
type Reader struct {
	client *permify.Client
}

// New возвращает читателя над клиентом c.
func New(c *permify.Client) *Reader { return &Reader{client: c} }

// Read — все кортежи сущностей типа entityType (постранично, до конца) по
// последнему снимку.
func (r *Reader) Read(ctx context.Context, entityType string) ([]relation.Tuple, error) {
	tuples, err := r.client.Read(ctx, permify.Filter{EntityType: entityType})
	if err != nil {
		return nil, err
	}
	out := make([]relation.Tuple, 0, len(tuples))
	for _, t := range tuples {
		out = append(out, relation.Tuple{
			Entity:   relation.Entity{Type: t.Entity.Type, ID: t.Entity.ID},
			Relation: t.Relation,
			Subject:  relation.Subject{Type: t.Subject.Type, ID: t.Subject.ID},
		})
	}
	return out, nil
}
