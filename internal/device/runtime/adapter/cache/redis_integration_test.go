//go:build integration

package cache

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/runtime/domain"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

var t0 = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

func newStore(t *testing.T) (*RedisStatusStore, redis.UniversalClient) {
	t.Helper()
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	return New(rdb), rdb
}

// Признак живости учитывается только у отслеживаемого (привязанного)
// устройства; переход UNKNOWN → ONLINE — смена с причиной RECONNECT,
// следующие признаки — без смены.
func TestHeartbeat_Transitions(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	ref := domain.DeviceRef{DeviceID: uuid.New(), TenantID: uuid.New(), SiteID: uuid.New()}

	_, _, tracked, err := s.Heartbeat(ctx, ref.DeviceID, t0, domain.HeartbeatTimeout)
	require.NoError(t, err)
	assert.False(t, tracked, "непривязанное устройство не отслеживается")

	require.NoError(t, s.Track(ctx, ref))
	tr, changed, tracked, err := s.Heartbeat(ctx, ref.DeviceID, t0, domain.HeartbeatTimeout)
	require.NoError(t, err)
	require.True(t, tracked)
	require.True(t, changed)
	assert.Equal(t, domain.Transition{Ref: ref, From: domain.StatusUnknown, To: domain.StatusOnline,
		Reason: domain.ReasonReconnect, LastSeenAt: t0, ChangedAt: t0}, tr)

	_, changed, _, err = s.Heartbeat(ctx, ref.DeviceID, t0.Add(30*time.Second), domain.HeartbeatTimeout)
	require.NoError(t, err)
	assert.False(t, changed, "признак без смены состояния события не даёт")
	l, found, err := s.Get(ctx, ref.DeviceID)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, domain.StatusOnline, l.Status)
	assert.Equal(t, t0.Add(30*time.Second), l.LastSeenAt)
	assert.Equal(t, ref, l.Ref)
}

// Обход отбирает только устройства со сроком не позже «сейчас»,
// переводит их в OFFLINE и убирает из индекса: повторный обход ничего не
// отбирает, а устройство с продлённым сроком не трогается.
func TestClaimExpired(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	silent := domain.DeviceRef{DeviceID: uuid.New(), TenantID: uuid.New()}
	alive := domain.DeviceRef{DeviceID: silent.DeviceID, TenantID: silent.TenantID}
	alive.DeviceID = uuid.New()
	for _, r := range []domain.DeviceRef{silent, alive} {
		require.NoError(t, s.Track(ctx, r))
		_, _, _, err := s.Heartbeat(ctx, r.DeviceID, t0, domain.HeartbeatTimeout)
		require.NoError(t, err)
	}
	_, _, _, err := s.Heartbeat(ctx, alive.DeviceID, t0.Add(60*time.Second), domain.HeartbeatTimeout)
	require.NoError(t, err)

	claim := func(at time.Time) []domain.Transition {
		var out []domain.Transition
		for shard := range domain.ShardCount {
			c, err := s.ClaimExpired(ctx, shard, at, 500, 0)
			require.NoError(t, err)
			out = append(out, c...)
		}
		return out
	}
	assert.Empty(t, claim(t0.Add(84*time.Second)), "до срока — ничего")
	got := claim(t0.Add(85 * time.Second))
	require.Len(t, got, 1)
	assert.Equal(t, domain.Transition{Ref: silent, From: domain.StatusOnline, To: domain.StatusOffline,
		Reason: domain.ReasonHeartbeatTimeout, LastSeenAt: t0, ChangedAt: t0.Add(85 * time.Second)}, got[0])
	assert.Empty(t, claim(t0.Add(90*time.Second)), "переход — один раз, устройство вне индекса")

	tr, changed, _, err := s.Heartbeat(ctx, silent.DeviceID, t0.Add(100*time.Second), domain.HeartbeatTimeout)
	require.NoError(t, err)
	require.True(t, changed)
	assert.Equal(t, domain.StatusOffline, tr.From, "возврат после потери связи — RECONNECT из OFFLINE")
}

// TC-FR23-03 (10h/04, casRule): одновременные обходы одного шарда дают
// ровно один переход на устройство — атомарность отбора — свойство
// хранилища.
func TestClaimExpired_ConcurrentOnce(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	tenant := uuid.New()
	const devices = 200
	for range devices {
		r := domain.DeviceRef{DeviceID: uuid.New(), TenantID: tenant}
		require.NoError(t, s.Track(ctx, r))
		_, _, _, err := s.Heartbeat(ctx, r.DeviceID, t0, domain.HeartbeatTimeout)
		require.NoError(t, err)
	}
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		total int
		seen  = map[uuid.UUID]int{}
	)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for shard := range domain.ShardCount {
				got, err := s.ClaimExpired(ctx, shard, t0.Add(2*time.Minute), 500, 0)
				assert.NoError(t, err)
				mu.Lock()
				total += len(got)
				for _, tr := range got {
					seen[tr.Ref.DeviceID]++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, devices, total)
	for id, n := range seen {
		assert.Equal(t, 1, n, "устройство %s", id)
	}
}

// Засев: устройству без записи — UNKNOWN и срок льготного периода в
// индексе; существующая запись не сбрасывается (засев не перекрывает
// признаки живости); отметка засева исчезает вместе с данными.
func TestSeed(t *testing.T) {
	t.Parallel()
	s, rdb := newStore(t)
	ctx := t.Context()
	live := domain.DeviceRef{DeviceID: uuid.New(), TenantID: uuid.New()}
	fresh := domain.DeviceRef{DeviceID: uuid.New(), TenantID: uuid.New(), SiteID: uuid.New()}
	// Сегменты устройств разные: срок у обоих истекает в один момент, и
	// разбор сегмента засеянного устройства забрал бы и живое (один прогон
	// из ShardCount).
	for domain.ShardOf(fresh.DeviceID) == domain.ShardOf(live.DeviceID) {
		fresh.DeviceID = uuid.New()
	}
	require.NoError(t, s.Track(ctx, live))
	_, _, _, err := s.Heartbeat(ctx, live.DeviceID, t0, domain.HeartbeatTimeout)
	require.NoError(t, err)

	n, err := s.Seed(ctx, []domain.DeviceRef{live, fresh}, t0.Add(domain.HeartbeatTimeout))
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	l, _, err := s.Get(ctx, live.DeviceID)
	require.NoError(t, err)
	assert.Equal(t, domain.StatusOnline, l.Status, "засев не сбрасывает живое устройство")
	l, found, err := s.Get(ctx, fresh.DeviceID)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, domain.StatusUnknown, l.Status)
	assert.Equal(t, fresh, l.Ref)

	got, err := s.ClaimExpired(ctx, domain.ShardOf(fresh.DeviceID), t0.Add(domain.HeartbeatTimeout), 500, 0)
	require.NoError(t, err)
	require.Len(t, got, 1, "молчащее засеянное устройство — OFFLINE по истечении льготного периода")
	assert.Equal(t, domain.StatusUnknown, got[0].From)

	seeded, err := s.Seeded(ctx)
	require.NoError(t, err)
	assert.False(t, seeded)
	require.NoError(t, s.MarkSeeded(ctx))
	seeded, err = s.Seeded(ctx)
	require.NoError(t, err)
	assert.True(t, seeded)
	require.NoError(t, rdb.FlushDB(ctx).Err())
	seeded, err = s.Seeded(ctx)
	require.NoError(t, err)
	assert.False(t, seeded, "утрата данных — утрата отметки")
}

// Смена организации сбрасывает состояние, отвязка снимает устройство с
// наблюдения (запись и место в индексе), возврат перехода восстанавливает
// прежнее состояние и место в индексе.
func TestTrackRemoveRequeue(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	ref := domain.DeviceRef{DeviceID: uuid.New(), TenantID: uuid.New()}
	require.NoError(t, s.Track(ctx, ref))
	_, _, _, err := s.Heartbeat(ctx, ref.DeviceID, t0, domain.HeartbeatTimeout)
	require.NoError(t, err)

	site := uuid.New()
	require.NoError(t, s.Track(ctx, domain.DeviceRef{DeviceID: ref.DeviceID, TenantID: ref.TenantID, SiteID: site}))
	l, _, err := s.Get(ctx, ref.DeviceID)
	require.NoError(t, err)
	assert.Equal(t, domain.StatusOnline, l.Status, "смена площадки состояние не меняет")
	assert.Equal(t, site, l.Ref.SiteID)

	got, err := s.ClaimExpired(ctx, domain.ShardOf(ref.DeviceID), t0.Add(time.Hour), 10, 0)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.NoError(t, s.Requeue(ctx, got[0]))
	l, _, err = s.Get(ctx, ref.DeviceID)
	require.NoError(t, err)
	assert.Equal(t, domain.StatusOnline, l.Status, "переход возвращён")
	again, err := s.ClaimExpired(ctx, domain.ShardOf(ref.DeviceID), t0.Add(time.Hour), 10, 0)
	require.NoError(t, err)
	assert.Len(t, again, 1, "следующий обход отбирает снова")

	other := uuid.New()
	require.NoError(t, s.Track(ctx, domain.DeviceRef{DeviceID: ref.DeviceID, TenantID: other}))
	l, _, err = s.Get(ctx, ref.DeviceID)
	require.NoError(t, err)
	assert.Equal(t, domain.StatusUnknown, l.Status, "другая организация — состояние сброшено")
	assert.Equal(t, other, l.Ref.TenantID)

	prev, found, err := s.Remove(ctx, ref.DeviceID)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, other, prev.Ref.TenantID)
	_, found, err = s.Get(ctx, ref.DeviceID)
	require.NoError(t, err)
	assert.False(t, found)
	_, found, err = s.Remove(ctx, ref.DeviceID)
	require.NoError(t, err)
	assert.False(t, found)
}

// Штатное отключение (R1.2.5): OFFLINE с причиной CLEAN_DISCONNECT и
// сроком возврата; повтор и опоздавшее событие (признак моложе) ничего не
// меняют; признак, принятый не позже отключения, срок не отменяет; не
// вернувшееся к сроку устройство обход переводит OFFLINE → OFFLINE с
// причиной NOT_RETURNED_AFTER_MAINTENANCE, а признак после — ONLINE.
func TestCleanDisconnect(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	ref := domain.DeviceRef{DeviceID: uuid.New(), TenantID: uuid.New(), SiteID: uuid.New()}
	shard := domain.ShardOf(ref.DeviceID)

	_, changed, tracked, err := s.CleanDisconnect(ctx, ref.DeviceID, t0, domain.MaintenanceWindow)
	require.NoError(t, err)
	assert.False(t, tracked || changed, "непривязанное устройство не отслеживается")

	require.NoError(t, s.Track(ctx, ref))
	_, _, _, err = s.Heartbeat(ctx, ref.DeviceID, t0, domain.HeartbeatTimeout)
	require.NoError(t, err)
	_, changed, tracked, err = s.CleanDisconnect(ctx, ref.DeviceID, t0.Add(-time.Second), domain.MaintenanceWindow)
	require.NoError(t, err)
	assert.True(t, tracked)
	assert.False(t, changed, "признак живости моложе отключения — событие опоздало")

	off := t0.Add(10 * time.Second)
	tr, changed, tracked, err := s.CleanDisconnect(ctx, ref.DeviceID, off, domain.MaintenanceWindow)
	require.NoError(t, err)
	require.True(t, tracked)
	require.True(t, changed)
	assert.Equal(t, domain.Transition{Ref: ref, From: domain.StatusOnline, To: domain.StatusOffline,
		Reason: domain.ReasonCleanDisconnect, LastSeenAt: t0, ChangedAt: off}, tr)
	_, changed, _, err = s.CleanDisconnect(ctx, ref.DeviceID, off, domain.MaintenanceWindow)
	require.NoError(t, err)
	assert.False(t, changed, "повтор события ничего не меняет")

	_, changed, _, err = s.Heartbeat(ctx, ref.DeviceID, off, domain.HeartbeatTimeout)
	require.NoError(t, err)
	assert.False(t, changed, "признак, принятый не позже отключения, — задержанный в пути")
	got, err := s.ClaimExpired(ctx, shard, t0.Add(domain.HeartbeatTimeout+time.Minute), 10, 0)
	require.NoError(t, err)
	assert.Empty(t, got, "срок признака живости штатно отключённое устройство не переводит")

	deadline := off.Add(domain.MaintenanceWindow)
	got, err = s.ClaimExpired(ctx, shard, deadline, 10, 0)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, domain.Transition{Ref: ref, From: domain.StatusOffline, To: domain.StatusOffline,
		Reason: domain.ReasonNotReturnedAfterMaintenance, LastSeenAt: t0, ChangedAt: deadline}, got[0])

	// Возврат перехода (событие не опубликовано): следующий обход
	// повторяет его с той же причиной.
	require.NoError(t, s.Requeue(ctx, got[0]))
	again, err := s.ClaimExpired(ctx, shard, deadline.Add(time.Second), 10, 0)
	require.NoError(t, err)
	require.Len(t, again, 1)
	assert.Equal(t, domain.ReasonNotReturnedAfterMaintenance, again[0].Reason)
	none, err := s.ClaimExpired(ctx, shard, deadline.Add(time.Hour), 10, 0)
	require.NoError(t, err)
	assert.Empty(t, none, "после перехода устройство вне индекса до признака живости")

	back := deadline.Add(time.Minute)
	tr, changed, _, err = s.Heartbeat(ctx, ref.DeviceID, back, domain.HeartbeatTimeout)
	require.NoError(t, err)
	require.True(t, changed)
	assert.Equal(t, domain.Transition{Ref: ref, From: domain.StatusOffline, To: domain.StatusOnline,
		Reason: domain.ReasonReconnect, LastSeenAt: back, ChangedAt: back}, tr)
}

// Возврат штатного отключения (событие не опубликовано) восстанавливает
// прежнее состояние со сроком признака живости: обход переводит
// устройство по HEARTBEAT_TIMEOUT, а не снимает его с наблюдения.
func TestCleanDisconnect_Requeue(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	ref := domain.DeviceRef{DeviceID: uuid.New(), TenantID: uuid.New()}
	require.NoError(t, s.Track(ctx, ref))
	_, _, _, err := s.Heartbeat(ctx, ref.DeviceID, t0, domain.HeartbeatTimeout)
	require.NoError(t, err)
	tr, changed, _, err := s.CleanDisconnect(ctx, ref.DeviceID, t0.Add(time.Second), domain.MaintenanceWindow)
	require.NoError(t, err)
	require.True(t, changed)
	require.NoError(t, s.Requeue(ctx, tr))
	l, _, err := s.Get(ctx, ref.DeviceID)
	require.NoError(t, err)
	assert.Equal(t, domain.StatusOnline, l.Status)

	got, err := s.ClaimExpired(ctx, domain.ShardOf(ref.DeviceID), t0.Add(domain.HeartbeatTimeout), 10, 0)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, domain.ReasonHeartbeatTimeout, got[0].Reason)
}
