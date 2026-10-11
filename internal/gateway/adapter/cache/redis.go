// Package cache — кэш положительных решений о доступе в Redis (C4 L4
// 10a/07-decision-cache.puml, RedisCache; R1.3.3): один на все реплики
// Gateway, поэтому сброс по событию смены роли, принятому одной репликой,
// действует на все.
package cache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"alveola/internal/gateway/app/scope"
	"alveola/internal/platform/authz"
)

// AllowTTL — срок жизни положительного решения. ВЫВЕДЕН, а не выбран
// (10a/07, ttlBudgetRule): публикация отзыва из outbox ≤ 5 с (P95) плюс
// срок жизни решения обязаны укладываться в обещанные 30 с окна отзыва
// (07-slo-catalog.md, раздел 5). Задаётся здесь, а не вызывающим: иначе
// значение, от которого зависит показатель безопасности, определялось бы
// в двух местах.
const AllowTTL = 25 * time.Second

// prefix — пространство ключей кэша в общей базе Redis приложения.
const prefix = "gateway:authz:"

// RedisCache — scope.DecisionCache в Redis. Решение — ключ
// gateway:authz:allow:<org>:<user>:<право>:<тип>:<id> со сроком AllowTTL;
// обратные индексы — множества ключей решений субъекта, ресурса и
// организации (gateway:authz:subject:…, …:resource:…, …:tenant:…) с тем же
// сроком, продлеваемым каждой записью. Метода записи отказа нет.
type RedisCache struct {
	c redis.UniversalClient
}

// New возвращает кэш над клиентом Redis приложения.
func New(c redis.UniversalClient) *RedisCache { return &RedisCache{c: c} }

func allowKey(k scope.Key) string {
	return fmt.Sprintf("%sallow:%s:%s:%s:%s:%s", prefix, k.TenantID, k.UserID, k.Permission, k.Resource.Type, k.Resource.ID)
}

func subjectKey(tenantID, userID uuid.UUID) string {
	return prefix + "subject:" + tenantID.String() + ":" + userID.String()
}

func resourceKey(tenantID uuid.UUID, r authz.Resource) string {
	return prefix + "resource:" + tenantID.String() + ":" + string(r.Type) + ":" + r.ID
}

func tenantKey(tenantID uuid.UUID) string { return prefix + "tenant:" + tenantID.String() }

// Get — scope.DecisionCache.
func (r *RedisCache) Get(ctx context.Context, k scope.Key) (bool, error) {
	n, err := r.c.Exists(ctx, allowKey(k)).Result()
	if err != nil {
		return false, fmt.Errorf("кэш решений: чтение: %w", err)
	}
	return n == 1, nil
}

// PutAllow — scope.DecisionCache: решение и его место в трёх обратных
// индексах одной транзакцией MULTI.
func (r *RedisCache) PutAllow(ctx context.Context, k scope.Key) error {
	key := allowKey(k)
	_, err := r.c.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.Set(ctx, key, "1", AllowTTL)
		for _, idx := range []string{subjectKey(k.TenantID, k.UserID), resourceKey(k.TenantID, k.Resource), tenantKey(k.TenantID)} {
			p.SAdd(ctx, idx, key)
			p.Expire(ctx, idx, AllowTTL)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("кэш решений: запись: %w", err)
	}
	return nil
}

// invalidate удаляет решения из индекса и сам индекс одним сценарием Lua:
// между чтением индекса и удалением новое решение не проскочит.
var invalidate = redis.NewScript(`
local keys = redis.call('SMEMBERS', KEYS[1])
for _, k in ipairs(keys) do redis.call('DEL', k) end
redis.call('DEL', KEYS[1])
return #keys`)

func (r *RedisCache) drop(ctx context.Context, index string) error {
	if err := invalidate.Run(ctx, r.c, []string{index}).Err(); err != nil {
		return fmt.Errorf("кэш решений: сброс %s: %w", index, err)
	}
	return nil
}

// InvalidateSubject — scope.DecisionCache.
func (r *RedisCache) InvalidateSubject(ctx context.Context, tenantID, userID uuid.UUID) error {
	return r.drop(ctx, subjectKey(tenantID, userID))
}

// InvalidateResource — scope.DecisionCache.
func (r *RedisCache) InvalidateResource(ctx context.Context, tenantID uuid.UUID, res authz.Resource) error {
	return r.drop(ctx, resourceKey(tenantID, res))
}

// InvalidateTenant — scope.DecisionCache.
func (r *RedisCache) InvalidateTenant(ctx context.Context, tenantID uuid.UUID) error {
	return r.drop(ctx, tenantKey(tenantID))
}

// RevocationTTL — срок метки отзыва прав (R1.3.11): заведомо больше
// окна отзыва (30 с) — метка, не снятая отказом за этот срок (субъект
// больше не обращался), наблюдением не становится.
const RevocationTTL = 5 * time.Minute

func revokedKey(tenantID, userID uuid.UUID) string {
	return prefix + "revoked:" + tenantID.String() + ":" + userID.String()
}

// MarkRevoked — bus.Revocations: права субъекта отозваны в момент at
// (фиксация транзакции отзыва, changed_at события). Повторная метка
// сохраняет более ранний момент: окно считается от первого отзыва.
func (r *RedisCache) MarkRevoked(ctx context.Context, tenantID, userID uuid.UUID, at time.Time) error {
	if err := r.c.SetNX(ctx, revokedKey(tenantID, userID), at.UnixMilli(), RevocationTTL).Err(); err != nil {
		return fmt.Errorf("кэш решений: метка отзыва: %w", err)
	}
	return nil
}

// TakeRevoked — scope.Revocations: момент отзыва и снятие метки одной
// командой GETDEL — две реплики не учтут один отзыв дважды.
func (r *RedisCache) TakeRevoked(ctx context.Context, tenantID, userID uuid.UUID) (time.Time, bool, error) {
	ms, err := r.c.GetDel(ctx, revokedKey(tenantID, userID)).Int64()
	if errors.Is(err, redis.Nil) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("кэш решений: метка отзыва: %w", err)
	}
	return time.UnixMilli(ms), true, nil
}

// Проверка на этапе компиляции.
var (
	_ scope.DecisionCache = (*RedisCache)(nil)
	_ scope.Revocations   = (*RedisCache)(nil)
)
