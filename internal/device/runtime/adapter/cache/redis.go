// Package cache — хранилище состояний связи и индекс обхода в Redis
// (C4 L4 10h/03-status-store.puml, Status Store; 13a-technology-stack.md,
// раздел 11.5: индекс присутствия устройств).
//
// Запись устройства — хеш runtime:device:{id} (организация, площадка,
// состояние, причина, последний признак, момент смены, срок); индекс
// обхода — сортированное множество runtime:liveness:{шард}, ключ
// сортировки — СРОК (последний признак плюс порог), а не время признака:
// порог применяется при записи, и обход отбирает «всё со сроком раньше
// сейчас» без знания порога (10h/04, deadlineIndexRule). Каждая операция,
// меняющая состояние, — один Lua-сценарий: решение о смене и запись
// атомарны.
//
// Хранилище не резервируется (10h/03, noBackupRule): утраченные записи
// восстанавливает засев из реестра (отметка runtime:seeded исчезает
// вместе с данными) и первый же признак живости.
package cache

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"alveola/internal/device/runtime/app/liveness"
	"alveola/internal/device/runtime/domain"
)

// Ключи хранилища.
const (
	devicePrefix = "runtime:device:"
	indexPrefix  = "runtime:liveness:"
	seededKey    = "runtime:seeded"
)

var (
	//go:embed heartbeat.lua
	heartbeatSource string
	//go:embed sweep.lua
	sweepSource string
	//go:embed requeue.lua
	requeueSource string
	//go:embed track.lua
	trackSource string
	//go:embed seed.lua
	seedSource string
	//go:embed remove.lua
	removeSource string
	//go:embed presence.lua
	presenceSource string
	//go:embed revoke.lua
	revokeSource string

	heartbeatScript = redis.NewScript(heartbeatSource)
	sweepScript     = redis.NewScript(sweepSource)
	requeueScript   = redis.NewScript(requeueSource)
	trackScript     = redis.NewScript(trackSource)
	seedScript      = redis.NewScript(seedSource)
	removeScript    = redis.NewScript(removeSource)
	presenceScript  = redis.NewScript(presenceSource)
	revokeScript    = redis.NewScript(revokeSource)
)

// RedisStatusStore — liveness.Store на Redis.
type RedisStatusStore struct {
	c redis.UniversalClient
}

var _ liveness.Store = (*RedisStatusStore)(nil)

// New возвращает хранилище.
func New(c redis.UniversalClient) *RedisStatusStore { return &RedisStatusStore{c: c} }

func deviceKey(id uuid.UUID) string { return devicePrefix + id.String() }

func indexKey(shard int) string { return indexPrefix + strconv.Itoa(shard) }

func keys(id uuid.UUID) []string { return []string{deviceKey(id), indexKey(domain.ShardOf(id))} }

// site — площадка в записи: пустая строка — нераспределено.
func site(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

func parseSite(s string) uuid.UUID {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil
	}
	return id
}

// fromMillis — момент из мс записи; 0 — «не было» (нулевое время).
func fromMillis(s string) time.Time {
	ms, err := strconv.ParseInt(s, 10, 64)
	if err != nil || ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// Heartbeat — liveness.Store.
func (s *RedisStatusStore) Heartbeat(ctx context.Context, id uuid.UUID, at time.Time, timeout time.Duration) (domain.Transition, bool, bool, error) {
	res, err := heartbeatScript.Run(ctx, s.c, keys(id), id.String(), at.UnixMilli(), timeout.Milliseconds()).Slice()
	if err != nil {
		return domain.Transition{}, false, false, fmt.Errorf("runtime: признак живости в Redis: %w", err)
	}
	code, _ := res[0].(int64) //nolint:errcheck // сценарий возвращает целое первым элементом
	switch code {
	case 0:
		return domain.Transition{}, false, false, nil
	case 2:
		return domain.Transition{}, false, true, nil
	}
	if len(res) != 5 {
		return domain.Transition{}, false, false, fmt.Errorf("runtime: неожиданный ответ сценария признака живости: %v", res)
	}
	prev, _ := res[1].(string)   //nolint:errcheck // nil — состояния не было
	tenant, _ := res[2].(string) //nolint:errcheck // строка сценария
	siteID, _ := res[3].(string) //nolint:errcheck // строка сценария
	moment, _ := res[4].(string) //nolint:errcheck // строка сценария
	tenantID, err := uuid.Parse(tenant)
	if err != nil {
		return domain.Transition{}, false, false, fmt.Errorf("runtime: организация в записи устройства: %w", err)
	}
	if prev == "" {
		prev = string(domain.StatusUnknown)
	}
	when := fromMillis(moment)
	return domain.Transition{
		Ref:  domain.DeviceRef{DeviceID: id, TenantID: tenantID, SiteID: parseSite(siteID)},
		From: domain.Status(prev), To: domain.StatusOnline, Reason: domain.ReasonReconnect,
		LastSeenAt: when, ChangedAt: when,
	}, true, true, nil
}

// ClaimExpired — liveness.Store.
func (s *RedisStatusStore) ClaimExpired(ctx context.Context, shard int, now time.Time, batch int, fence int64) ([]domain.Transition, error) {
	res, err := sweepScript.Run(ctx, s.c, []string{indexKey(shard), fenceKey(shard)},
		now.UnixMilli(), batch, devicePrefix, fence).StringSlice()
	if err != nil {
		if strings.Contains(err.Error(), "STALE_FENCE") {
			return nil, fmt.Errorf("runtime: шард %d, номер %d: %w", shard, fence, liveness.ErrStaleFence)
		}
		return nil, fmt.Errorf("runtime: отбор просроченных в Redis: %w", err)
	}
	if len(res)%6 != 0 {
		return nil, fmt.Errorf("runtime: неожиданный ответ сценария отбора: %v", res)
	}
	out := make([]domain.Transition, 0, len(res)/6)
	for i := 0; i < len(res); i += 6 {
		id, idErr := uuid.Parse(res[i])
		tenant, tErr := uuid.Parse(res[i+2])
		if err := errors.Join(idErr, tErr); err != nil {
			return nil, fmt.Errorf("runtime: запись устройства %q: %w", res[i], err)
		}
		out = append(out, domain.Transition{
			Ref:        domain.DeviceRef{DeviceID: id, TenantID: tenant, SiteID: parseSite(res[i+3])},
			From:       domain.Status(res[i+1]),
			To:         domain.StatusOffline,
			Reason:     domain.Reason(res[i+5]),
			LastSeenAt: fromMillis(res[i+4]),
			ChangedAt:  time.UnixMilli(now.UnixMilli()).UTC(),
		})
	}
	return out, nil
}

// Requeue — liveness.Store. Переход в OFFLINE возвращается в индекс со
// сроком, равным моменту перехода (уже истёкшим): следующий обход отберёт
// устройство снова. Переход в ONLINE — прежнее состояние; запись в
// индексе со сроком признака уже есть.
func (s *RedisStatusStore) Requeue(ctx context.Context, t domain.Transition) error {
	deadline := t.ChangedAt.UnixMilli()
	prevReason := ""
	switch {
	case t.To == domain.StatusOnline, t.Reason == domain.ReasonCleanDisconnect:
		// Переход в ONLINE и штатное отключение (R1.2.5) — прежний срок
		// признака живости: устройство было на связи.
		deadline = t.LastSeenAt.Add(domain.HeartbeatTimeout).UnixMilli()
	case t.Reason == domain.ReasonNotReturnedAfterMaintenance:
		// OFFLINE → OFFLINE: возвращается причина штатного отключения, срок
		// — уже истёкший, и следующий обход повторит переход.
		prevReason = string(domain.ReasonCleanDisconnect)
	}
	err := requeueScript.Run(ctx, s.c, keys(t.Ref.DeviceID), t.Ref.DeviceID.String(), string(t.To),
		strconv.FormatInt(t.ChangedAt.UnixMilli(), 10), string(t.From), deadline, prevReason).Err()
	if err != nil {
		return fmt.Errorf("runtime: возврат перехода в Redis: %w", err)
	}
	return nil
}

// CleanDisconnect — liveness.Store (R1.2.5).
func (s *RedisStatusStore) CleanDisconnect(ctx context.Context, id uuid.UUID, at time.Time, window time.Duration) (domain.Transition, bool, bool, error) {
	at = time.UnixMilli(at.UnixMilli()).UTC()
	res, err := presenceScript.Run(ctx, s.c, keys(id), id.String(), at.UnixMilli(), at.Add(window).UnixMilli()).Slice()
	if err != nil {
		return domain.Transition{}, false, false, fmt.Errorf("runtime: штатное отключение в Redis: %w", err)
	}
	code, _ := res[0].(int64) //nolint:errcheck // сценарий возвращает целое первым элементом
	switch code {
	case 0:
		return domain.Transition{}, false, false, nil
	case 2:
		return domain.Transition{}, false, true, nil
	}
	if len(res) != 5 {
		return domain.Transition{}, false, false, fmt.Errorf("runtime: неожиданный ответ сценария отключения: %v", res)
	}
	prev, _ := res[1].(string)   //nolint:errcheck // строка сценария
	tenant, _ := res[2].(string) //nolint:errcheck // строка сценария
	siteID, _ := res[3].(string) //nolint:errcheck // строка сценария
	last, _ := res[4].(string)   //nolint:errcheck // строка сценария
	tenantID, err := uuid.Parse(tenant)
	if err != nil {
		return domain.Transition{}, false, false, fmt.Errorf("runtime: организация в записи устройства: %w", err)
	}
	return domain.Transition{
		Ref:  domain.DeviceRef{DeviceID: id, TenantID: tenantID, SiteID: parseSite(siteID)},
		From: domain.Status(prev), To: domain.StatusOffline, Reason: domain.ReasonCleanDisconnect,
		LastSeenAt: fromMillis(last), ChangedAt: at,
	}, true, true, nil
}

// CertificateRevoked — liveness.Store (R1.6.2).
func (s *RedisStatusStore) CertificateRevoked(ctx context.Context, ref domain.DeviceRef, at time.Time) (domain.Transition, bool, error) {
	at = time.UnixMilli(at.UnixMilli()).UTC()
	res, err := revokeScript.Run(ctx, s.c, keys(ref.DeviceID), ref.DeviceID.String(), at.UnixMilli(), ref.TenantID.String()).Slice()
	if err != nil {
		return domain.Transition{}, false, fmt.Errorf("runtime: отзыв сертификата в Redis: %w", err)
	}
	code, _ := res[0].(int64) //nolint:errcheck // сценарий возвращает целое первым элементом
	t := domain.Transition{Ref: ref, From: domain.StatusUnknown, To: domain.StatusOffline,
		Reason: domain.ReasonCertificateRevoked, LastSeenAt: at, ChangedAt: at}
	switch code {
	case 0:
		return t, true, nil
	case 2:
		return domain.Transition{}, false, nil
	}
	if len(res) != 4 {
		return domain.Transition{}, false, fmt.Errorf("runtime: неожиданный ответ сценария отзыва: %v", res)
	}
	prev, _ := res[1].(string)   //nolint:errcheck // строка сценария
	siteID, _ := res[2].(string) //nolint:errcheck // строка сценария
	last, _ := res[3].(string)   //nolint:errcheck // строка сценария
	t.From, t.Ref.SiteID = domain.Status(prev), parseSite(siteID)
	if seen := fromMillis(last); !seen.IsZero() {
		t.LastSeenAt = seen
	}
	return t, true, nil
}

// Track — liveness.Store.
func (s *RedisStatusStore) Track(ctx context.Context, ref domain.DeviceRef) error {
	if err := trackScript.Run(ctx, s.c, keys(ref.DeviceID), ref.DeviceID.String(), ref.TenantID.String(), site(ref.SiteID)).Err(); err != nil {
		return fmt.Errorf("runtime: запись привязанного устройства в Redis: %w", err)
	}
	return nil
}

// Remove — liveness.Store.
func (s *RedisStatusStore) Remove(ctx context.Context, id uuid.UUID) (domain.Liveness, bool, error) {
	res, err := removeScript.Run(ctx, s.c, keys(id), id.String()).Slice()
	if err != nil {
		return domain.Liveness{}, false, fmt.Errorf("runtime: снятие устройства с наблюдения в Redis: %w", err)
	}
	if len(res) != 6 {
		return domain.Liveness{}, false, nil
	}
	f := make([]string, len(res))
	for i, v := range res {
		f[i], _ = v.(string) //nolint:errcheck // nil — поля нет
	}
	return liveness6(id, f), true, nil
}

// liveness6 — запись из полей tenant, site, status, reason, last_seen,
// changed.
func liveness6(id uuid.UUID, f []string) domain.Liveness {
	tenant, _ := uuid.Parse(f[0]) //nolint:errcheck // неразбираемая — uuid.Nil
	return domain.Liveness{
		Ref:        domain.DeviceRef{DeviceID: id, TenantID: tenant, SiteID: parseSite(f[1])},
		Status:     domain.Status(f[2]),
		Reason:     domain.Reason(f[3]),
		LastSeenAt: fromMillis(f[4]),
		ChangedAt:  fromMillis(f[5]),
	}
}

// Seed — liveness.Store. Устройства засеваются конвейером сценариев:
// один обмен с Redis на партию, а не на устройство.
func (s *RedisStatusStore) Seed(ctx context.Context, refs []domain.DeviceRef, deadline time.Time) (int, error) {
	if len(refs) == 0 {
		return 0, nil
	}
	// Сценарий загружается заранее: в конвейере EVALSHA без загруженного
	// сценария вернул бы NOSCRIPT на каждую команду.
	if err := seedScript.Load(ctx, s.c).Err(); err != nil {
		return 0, fmt.Errorf("runtime: загрузка сценария засева: %w", err)
	}
	pipe := s.c.Pipeline()
	cmds := make([]*redis.Cmd, len(refs))
	for i, r := range refs {
		cmds[i] = seedScript.EvalSha(ctx, pipe, keys(r.DeviceID), r.DeviceID.String(), r.TenantID.String(),
			site(r.SiteID), deadline.UnixMilli())
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, fmt.Errorf("runtime: засев индекса в Redis: %w", err)
	}
	created := 0
	for _, c := range cmds {
		if n, _ := c.Int(); n == 1 { //nolint:errcheck // ошибка конвейера проверена выше
			created++
		}
	}
	return created, nil
}

// Seeded — liveness.Store.
func (s *RedisStatusStore) Seeded(ctx context.Context) (bool, error) {
	n, err := s.c.Exists(ctx, seededKey).Result()
	if err != nil {
		return false, fmt.Errorf("runtime: отметка засева в Redis: %w", err)
	}
	return n == 1, nil
}

// MarkSeeded — liveness.Store. Отметка без срока жизни: исчезает только
// вместе с данными хранилища.
func (s *RedisStatusStore) MarkSeeded(ctx context.Context) error {
	if err := s.c.Set(ctx, seededKey, "1", 0).Err(); err != nil {
		return fmt.Errorf("runtime: отметка засева в Redis: %w", err)
	}
	return nil
}

// Get — liveness.Store.
func (s *RedisStatusStore) Get(ctx context.Context, id uuid.UUID) (domain.Liveness, bool, error) {
	res, err := s.c.HMGet(ctx, deviceKey(id), "tenant", "site", "status", "reason", "last_seen", "changed").Result()
	if err != nil {
		return domain.Liveness{}, false, fmt.Errorf("runtime: запись устройства в Redis: %w", err)
	}
	if res[0] == nil {
		return domain.Liveness{}, false, nil
	}
	f := make([]string, len(res))
	for i, v := range res {
		f[i], _ = v.(string) //nolint:errcheck // nil — поля нет
	}
	return liveness6(id, f), true, nil
}
