// Package authzpurge — шаг саги удаления данных организации «отношения в
// движке авторизации» (R1.5.3; 10k/07, bothCopiesRule; 10e/11,
// deletionScope: «отношения в движке — ОБЯЗАТЕЛЬНО, иначе „удалённый“
// пользователь остаётся в графе прав»).
package authzpurge

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"alveola/internal/platform/authz/permify"
	"alveola/internal/scheduler/app/datareq"
)

// Client — чтение и удаление кортежей Permify (authz/permify.Client).
type Client interface {
	Read(ctx context.Context, f permify.Filter) ([]permify.Tuple, error)
	Delete(ctx context.Context, f permify.Filter) (string, error)
}

// Relations — удаление отношений организации в Permify.
type Relations struct {
	client Client
}

var _ datareq.RelationsPurger = (*Relations)(nil)

// New — шаг над клиентом Permify.
func New(c Client) *Relations { return &Relations{client: c} }

// PurgeTenant удаляет все отношения организации: её собственные
// (organization:T — роли участников), площадок и устройств, связанных с
// ней. Площадки и устройства находятся по отношениям в самом движке
// (site:S#organization@organization:T, device:D#organization@organization:T),
// а не по таблицам: к этому шагу площадки и привязки в таблицах уже
// удалены, а движок ещё помнит их. Роли пользователей на площадках —
// отношения сущности site:S — уходят вместе с площадкой. Повтор находит
// пустоту и ничего не удаляет. Отношения, которые запишет публикатор
// после шага (запись, ждавшая публикации), удалит сверка authz_relation
// публикатора (R1.3.4): в таблицах их больше нет.
func (r *Relations) PurgeTenant(ctx context.Context, tenantID uuid.UUID) (int, error) {
	org := tenantID.String()
	var deleted int
	for _, entity := range []string{"site", "device"} {
		tuples, err := r.client.Read(ctx, permify.Filter{EntityType: entity, Relation: "organization",
			SubjectType: "organization", SubjectIDs: []string{org}})
		if err != nil {
			return deleted, fmt.Errorf("authz: отношения %s организации: %w", entity, err)
		}
		ids := make([]string, 0, len(tuples))
		seen := map[string]bool{}
		for _, t := range tuples {
			if !seen[t.Entity.ID] {
				seen[t.Entity.ID] = true
				ids = append(ids, t.Entity.ID)
			}
		}
		if len(ids) == 0 {
			continue
		}
		if _, err := r.client.Delete(ctx, permify.Filter{EntityType: entity, EntityIDs: ids}); err != nil {
			return deleted, fmt.Errorf("authz: удаление отношений %s организации: %w", entity, err)
		}
		deleted += len(ids)
	}
	if _, err := r.client.Delete(ctx, permify.Filter{EntityType: "organization", EntityIDs: []string{org}}); err != nil {
		return deleted, fmt.Errorf("authz: удаление отношений организации: %w", err)
	}
	return deleted + 1, nil
}
