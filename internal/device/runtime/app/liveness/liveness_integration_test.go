//go:build integration

package liveness_test

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/runtime/adapter/bus"
	"alveola/internal/device/runtime/adapter/cache"
	"alveola/internal/device/runtime/app/liveness"
	"alveola/internal/device/runtime/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

var t0 = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

type env struct {
	tenants testkit.Tenants
	admin   *pgx.Conn
	rdb     redis.UniversalClient
	clock   *clock.Fake
	tracker *liveness.Tracker
	sweeper *liveness.Sweeper
	store   *cache.RedisStatusStore
	pool    *pg.Pool
	prod    *bus.StatusChangeProducer
	bound   boundLister
}

// newEnv — база с фикстурой двух организаций (у каждой одно привязанное
// устройство), Redis, поддельные часы; события — в runtime.outbox.
func newEnv(t *testing.T) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	tenants := testkit.TwoTenants(t, db)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })

	clk := clock.NewFake(t0)
	events, err := inproc.OutboxPublisher(outbox.Table("runtime"), clk)
	require.NoError(t, err)
	store := cache.New(rdb)
	producer := bus.NewStatusChangeProducer(pool, events)
	lister, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, lister.Close(context.Background())) })
	return &env{
		tenants: tenants, admin: admin, rdb: rdb, clock: clk, store: store, pool: pool, prod: producer,
		tracker: liveness.NewTracker(store, producer, clk, nil),
		bound:   boundLister{lister},
		sweeper: liveness.NewSweeper(store, producer, boundLister{lister}, clk, nil),
	}
}

// boundLister — привязанные устройства, как их отдаёт порт Device
// Identity (ListBoundDevices, R2.5.5): засев обхода читает их не из
// схемы devices, а у владельца схемы; тесту модуля runtime достаточно
// той же выборки.
type boundLister struct{ conn *pgx.Conn }

func (l boundLister) ListBound(ctx context.Context) ([]domain.DeviceRef, error) {
	rows, err := l.conn.Query(ctx, `SELECT device_id, tenant_id, coalesce(site_id, '00000000-0000-0000-0000-000000000000')
		FROM devices.devices WHERE status = 'BOUND' ORDER BY device_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.DeviceRef, error) {
		var ref domain.DeviceRef
		return ref, r.Scan(&ref.DeviceID, &ref.TenantID, &ref.SiteID)
	})
}

// event — событие device.status.changed из runtime.outbox.
type event struct {
	TenantID   uuid.UUID  `json:"tenant_id"`
	DeviceID   uuid.UUID  `json:"device_id"`
	SiteID     *uuid.UUID `json:"site_id"`
	Status     string     `json:"status"`
	Reason     string     `json:"reason"`
	LastSeenAt int64      `json:"last_seen_at"`
	ChangedAt  int64      `json:"changed_at"`
}

// events — события устройств devices (все, если не заданы) в порядке
// записи. Устройства обеих организаций фикстуры засеваются, и молчащее
// устройство другой организации в проверке одного устройства не нужно.
func (e *env) events(t *testing.T, devices ...uuid.UUID) []event {
	t.Helper()
	q := `SELECT payload FROM runtime.outbox WHERE topic = 'device.status.changed.v1'`
	args := []any{}
	if len(devices) > 0 {
		q += ` AND (payload->>'device_id')::uuid = ANY($1)`
		args = append(args, devices)
	}
	rows, err := e.admin.Query(t.Context(), q+` ORDER BY seq`, args...)
	require.NoError(t, err)
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	out := make([]event, len(payloads))
	for i, p := range payloads {
		require.NoError(t, json.Unmarshal(p, &out[i]))
	}
	return out
}

// sweepUntil сдвигает часы шагами обхода (5 с) до момента until, выполняя
// обход на каждом шаге, как Run.
func (e *env) sweepUntil(t *testing.T, until time.Time) {
	t.Helper()
	for !e.clock.Now().After(until) {
		_, err := e.sweeper.SweepOnce(t.Context())
		require.NoError(t, err)
		e.clock.Advance(domain.SweepInterval)
	}
}

// TC-NFR-PERF3-01: устройство замолкает — состояние «нет связи»
// фиксируется не позднее 90 с после последнего признака живости с учётом
// периода обхода. Проверяется худший случай: признак приходит при
// разных сдвигах относительно моментов обхода, в том числе сразу после
// обхода.
func TestNFR_PERF3_01_DetectionWithin90s(t *testing.T) {
	t.Parallel()
	for _, offset := range []time.Duration{0, time.Millisecond, 2500 * time.Millisecond, 4999 * time.Millisecond} {
		e := newEnv(t)
		ctx := t.Context()
		device := e.tenants.A.DeviceIDs[0]
		_, err := e.sweeper.SweepOnce(ctx) // засев: устройство в наблюдении
		require.NoError(t, err)
		e.clock.Advance(offset)
		last := e.clock.Now()
		require.NoError(t, e.tracker.OnHeartbeat(ctx, device, last))
		e.clock.Set(t0.Add(domain.SweepInterval)) // моменты обхода — t0 + 5k с

		var detected time.Time
		for i := 0; i < 40 && detected.IsZero(); i++ {
			_, err := e.sweeper.SweepOnce(ctx)
			require.NoError(t, err)
			for _, ev := range e.events(t, device) {
				if ev.Status == "OFFLINE" {
					detected = e.clock.Now()
				}
			}
			e.clock.Advance(domain.SweepInterval)
		}
		require.False(t, detected.IsZero(), "сдвиг %s: потеря связи не обнаружена", offset)
		assert.LessOrEqual(t, detected.Sub(last), domain.DetectionBudget, "сдвиг %s: обнаружение ≤ 90 с", offset)
		assert.GreaterOrEqual(t, detected.Sub(last), domain.HeartbeatTimeout, "сдвиг %s: не раньше порога", offset)
	}
}

// US-310 (TC-NFR-PERF3-02): «Given интервал передачи показаний 300 с,
// When устройство работает исправно, Then оно не переходит в состояние
// „нет связи“ между передачами; When устройство замолчало, Then потеря
// связи обнаружена не позднее 90 с». Показаний за 20 минут нет вовсе —
// состояние связи держит признак живости раз в 30 с (FR-18a); после
// последнего признака — OFFLINE с причиной HEARTBEAT_TIMEOUT, организацией
// и моментом последнего признака.
func TestUS310_HeartbeatKeepsOnlineDespiteTelemetryInterval(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	device := e.tenants.A.DeviceIDs[0]
	_, err := e.sweeper.SweepOnce(ctx)
	require.NoError(t, err)

	nextHeartbeat := e.clock.Now()
	end := t0.Add(20 * time.Minute)
	for e.clock.Now().Before(end) {
		if !e.clock.Now().Before(nextHeartbeat) {
			require.NoError(t, e.tracker.OnHeartbeat(ctx, device, e.clock.Now()))
			nextHeartbeat = nextHeartbeat.Add(30 * time.Second)
		}
		_, err := e.sweeper.SweepOnce(ctx)
		require.NoError(t, err)
		e.clock.Advance(domain.SweepInterval)
	}
	evs := e.events(t, device)
	require.Len(t, evs, 1, "за 20 минут — только переход в ONLINE")
	assert.Equal(t, "ONLINE", evs[0].Status)
	assert.Equal(t, "RECONNECT", evs[0].Reason)

	last := nextHeartbeat.Add(-30 * time.Second)
	e.sweepUntil(t, last.Add(domain.DetectionBudget))
	evs = e.events(t, device)
	require.Len(t, evs, 2)
	off := evs[1]
	assert.Equal(t, "OFFLINE", off.Status)
	assert.Equal(t, "HEARTBEAT_TIMEOUT", off.Reason)
	assert.Equal(t, e.tenants.A.ID, off.TenantID)
	assert.Equal(t, device, off.DeviceID)
	assert.Nil(t, off.SiteID)
	assert.Equal(t, last.UnixMilli(), off.LastSeenAt)
	assert.LessOrEqual(t, off.ChangedAt-off.LastSeenAt, domain.DetectionBudget.Milliseconds())
}

// TC-NFR-PERF3-02 (tenant-isolation.md, строка И-8) и «пустой индекс не
// означает, что все устройства молчат»: после полной утраты хранилища
// индекс засевается из реестра (по отсутствию отметки засева), живое
// устройство отмечается в льготный период, молчащее — обнаруживается за
// «льготный период + порог + обход», и шторма по всему парку нет. Без
// засева устройства без записи обход не трогает вовсе.
func TestNFR_PERF3_02_SeedAfterStoreLoss(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	live, silent := e.tenants.A.DeviceIDs[0], e.tenants.B.DeviceIDs[0]

	// Пустое хранилище и отметка засева — обход ничего не публикует.
	require.NoError(t, e.store.MarkSeeded(ctx))
	e.sweepUntil(t, t0.Add(3*time.Minute))
	assert.Empty(t, e.events(t), "пустой индекс — не «все молчат»")

	require.NoError(t, e.rdb.FlushDB(ctx).Err()) // утрата хранилища
	lost := e.clock.Now()
	_, err := e.sweeper.SweepOnce(ctx) // отметки нет — засев
	require.NoError(t, err)
	l, found, err := e.store.Get(ctx, silent)
	require.NoError(t, err)
	require.True(t, found, "привязанное устройство засеяно")
	assert.Equal(t, domain.StatusUnknown, l.Status)
	assert.Equal(t, e.tenants.B.ID, l.Ref.TenantID)

	for e.clock.Now().Before(lost.Add(domain.HeartbeatTimeout + domain.SweepInterval + domain.SweepInterval)) {
		require.NoError(t, e.tracker.OnHeartbeat(ctx, live, e.clock.Now()))
		_, err := e.sweeper.SweepOnce(ctx)
		require.NoError(t, err)
		e.clock.Advance(domain.SweepInterval)
	}
	evs := e.events(t)
	require.Len(t, evs, 2, "ONLINE живого и OFFLINE молчащего — и только")
	byDevice := map[uuid.UUID]event{evs[0].DeviceID: evs[0], evs[1].DeviceID: evs[1]}
	assert.Equal(t, "ONLINE", byDevice[live].Status)
	assert.Equal(t, "OFFLINE", byDevice[silent].Status)
	assert.Equal(t, "HEARTBEAT_TIMEOUT", byDevice[silent].Reason)
	assert.Equal(t, e.tenants.B.ID, byDevice[silent].TenantID)
	assert.Equal(t, byDevice[silent].ChangedAt, byDevice[silent].LastSeenAt,
		"признака после утраты не было — последним считается момент обнаружения")

	require.NoError(t, e.tracker.OnHeartbeat(ctx, silent, e.clock.Now()))
	evs = e.events(t)
	assert.Equal(t, "RECONNECT", evs[len(evs)-1].Reason, "возврат закрывает тревогу")
}

// Смена привязки (10h/02, bindingChangeRule): отвязка снимает устройство
// с наблюдения и публикует прежней организации OFFLINE с причиной
// DEVICE_UNBOUND; тревоги о потере связи по нему потом не будет. Новая
// привязка ставит устройство на наблюдение с состоянием UNKNOWN.
func TestBindingChangeStopsWatching(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	device := e.tenants.A.DeviceIDs[0]
	_, err := e.sweeper.SweepOnce(ctx)
	require.NoError(t, err)
	require.NoError(t, e.tracker.OnHeartbeat(ctx, device, e.clock.Now()))
	e.clock.Advance(10 * time.Second)

	require.NoError(t, e.tracker.OnBindingChanged(ctx, liveness.BindingChange{
		DeviceID: device, PreviousTenantID: e.tenants.A.ID, ChangedAt: e.clock.Now(),
	}))
	e.sweepUntil(t, t0.Add(5*time.Minute))
	evs := e.events(t, device)
	require.Len(t, evs, 2, "ONLINE и DEVICE_UNBOUND — тревоги о потере связи нет")
	assert.Equal(t, "OFFLINE", evs[1].Status)
	assert.Equal(t, "DEVICE_UNBOUND", evs[1].Reason)
	assert.Equal(t, e.tenants.A.ID, evs[1].TenantID)
	assert.Equal(t, t0.UnixMilli(), evs[1].LastSeenAt)

	_, _, tracked, err := e.store.Heartbeat(ctx, device, e.clock.Now(), domain.HeartbeatTimeout)
	require.NoError(t, err)
	assert.False(t, tracked, "отвязанное устройство не отслеживается")

	require.NoError(t, e.tracker.OnBindingChanged(ctx, liveness.BindingChange{
		DeviceID: device, TenantID: e.tenants.B.ID, ChangedAt: e.clock.Now(),
	}))
	l, found, err := e.store.Get(ctx, device)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, domain.StatusUnknown, l.Status)
	assert.Equal(t, e.tenants.B.ID, l.Ref.TenantID)
}

// Принудительная перепривязка (FORCE_REBOUND, R1.4.5): прежней
// организации — OFFLINE с причиной DEVICE_UNBOUND (её тревоги по
// устройству закрываются), устройство — на наблюдении в новой организации
// с состоянием UNKNOWN; обход прежней организации тревоги о потере связи
// не присылает.
func TestForceReboundReleasesPreviousTenant(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	device := e.tenants.A.DeviceIDs[0]
	_, err := e.sweeper.SweepOnce(ctx)
	require.NoError(t, err)
	require.NoError(t, e.tracker.OnHeartbeat(ctx, device, e.clock.Now()))
	e.clock.Advance(10 * time.Second)

	require.NoError(t, e.tracker.OnBindingChanged(ctx, liveness.BindingChange{
		DeviceID: device, TenantID: e.tenants.B.ID, PreviousTenantID: e.tenants.A.ID, ChangedAt: e.clock.Now(),
	}))
	evs := e.events(t, device)
	require.Len(t, evs, 2)
	assert.Equal(t, "DEVICE_UNBOUND", evs[1].Reason)
	assert.Equal(t, e.tenants.A.ID, evs[1].TenantID, "событие — прежней организации")
	l, found, err := e.store.Get(ctx, device)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, domain.StatusUnknown, l.Status)
	assert.Equal(t, e.tenants.B.ID, l.Ref.TenantID)
	e.sweepUntil(t, t0.Add(5*time.Minute))
	for _, ev := range e.events(t, device) {
		if ev.Reason == "HEARTBEAT_TIMEOUT" {
			assert.Equal(t, e.tenants.B.ID, ev.TenantID, "потеря связи — только в новой организации")
		}
	}
}

// R1.2.5 (FR-23, FR-19b): устройство подключилось (вебхук присутствия) —
// ONLINE без ожидания признака; штатно отключилось перед перезагрузкой в
// новую прошивку — OFFLINE с причиной CLEAN_DISCONNECT, и порог признака
// живости его не переводит; не вернулось за 10 минут — событие
// NOT_RETURNED_AFTER_MAINTENANCE (по нему Monitoring & Rules создаёт
// тревогу). Обрыв состояния не меняет. Второе устройство вернулось к
// сроку — RECONNECT, без NOT_RETURNED.
func TestPresence_NotReturnedAfterMaintenance(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	lost, back := e.tenants.A.DeviceIDs[0], e.tenants.B.DeviceIDs[0]
	_, err := e.sweeper.SweepOnce(ctx)
	require.NoError(t, err)

	for _, d := range []uuid.UUID{lost, back} {
		require.NoError(t, e.tracker.OnPresence(ctx, d, domain.PresenceConnected, e.clock.Now()))
		require.NoError(t, e.tracker.OnPresence(ctx, d, domain.PresenceDisconnectedAbnormal, e.clock.Now()))
	}
	for _, d := range []uuid.UUID{lost, back} {
		evs := e.events(t, d)
		require.Len(t, evs, 1, "подключение — ONLINE, обрыв — без перехода")
		assert.Equal(t, "ONLINE", evs[0].Status)
	}

	e.clock.Advance(20 * time.Second)
	off := e.clock.Now()
	for _, d := range []uuid.UUID{lost, back} {
		require.NoError(t, e.tracker.OnPresence(ctx, d, domain.PresenceDisconnectedClean, off))
	}
	e.sweepUntil(t, off.Add(2*time.Minute))
	require.NoError(t, e.tracker.OnPresence(ctx, back, domain.PresenceConnected, e.clock.Now()))
	e.sweepUntil(t, off.Add(domain.MaintenanceWindow+domain.SweepInterval))

	evs := e.events(t, lost)
	require.Len(t, evs, 3)
	assert.Equal(t, []string{"OFFLINE", "CLEAN_DISCONNECT"}, []string{evs[1].Status, evs[1].Reason})
	assert.Equal(t, off.UnixMilli(), evs[1].ChangedAt)
	assert.Equal(t, []string{"OFFLINE", "NOT_RETURNED_AFTER_MAINTENANCE"}, []string{evs[2].Status, evs[2].Reason})
	assert.Equal(t, e.tenants.A.ID, evs[2].TenantID)
	assert.GreaterOrEqual(t, evs[2].ChangedAt, off.Add(domain.MaintenanceWindow).UnixMilli())
	assert.LessOrEqual(t, evs[2].ChangedAt, off.Add(domain.MaintenanceWindow+domain.SweepInterval).UnixMilli())

	// Вернувшееся устройство признаков живости дальше не шлёт — после
	// возврата оно теряет связь по обычному порогу.
	evs = e.events(t, back)
	require.Len(t, evs, 4)
	assert.Equal(t, "CLEAN_DISCONNECT", evs[1].Reason)
	assert.Equal(t, []string{"ONLINE", "RECONNECT"}, []string{evs[2].Status, evs[2].Reason})
	assert.Equal(t, []string{"OFFLINE", "HEARTBEAT_TIMEOUT"}, []string{evs[3].Status, evs[3].Reason})
}

// R1.6.2 (FR-22e, US-507; 10h/06, reasonMatters): сертификат устройства
// отозван организацией без отвязки — OFFLINE с причиной
// CERTIFICATE_REVOKED и снятие с обхода: порог признака живости тревоги о
// потере связи не даёт. Запись остаётся: признак живости после нового
// выпуска сертификата — ONLINE (RECONNECT). Отзыв, пришедший от прежней
// организации перепривязанного устройства, ничего не меняет; отзыв
// устройства без записи (хранилище утрачено) — событие из UNKNOWN, чтобы
// тревоги всё равно закрылись.
func TestCertificateRevokedStopsSweeping(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	device := e.tenants.A.DeviceIDs[0]
	_, err := e.sweeper.SweepOnce(ctx)
	require.NoError(t, err)
	require.NoError(t, e.tracker.OnHeartbeat(ctx, device, e.clock.Now()))
	e.clock.Advance(10 * time.Second)
	revokedAt := e.clock.Now()

	require.NoError(t, e.tracker.OnCertificateRevoked(ctx, device, e.tenants.B.ID, revokedAt))
	assert.Len(t, e.events(t, device), 1, "отзыв от другой организации — без события")

	require.NoError(t, e.tracker.OnCertificateRevoked(ctx, device, e.tenants.A.ID, revokedAt))
	e.sweepUntil(t, t0.Add(5*time.Minute))
	evs := e.events(t, device)
	require.Len(t, evs, 2, "ONLINE и CERTIFICATE_REVOKED — тревоги о потере связи нет")
	assert.Equal(t, "OFFLINE", evs[1].Status)
	assert.Equal(t, "CERTIFICATE_REVOKED", evs[1].Reason)
	assert.Equal(t, e.tenants.A.ID, evs[1].TenantID)
	assert.Equal(t, t0.UnixMilli(), evs[1].LastSeenAt)
	assert.Equal(t, revokedAt.UnixMilli(), evs[1].ChangedAt)
	l, found, err := e.store.Get(ctx, device)
	require.NoError(t, err)
	require.True(t, found, "устройство привязано — запись остаётся")
	assert.Equal(t, domain.StatusOffline, l.Status)
	assert.Equal(t, domain.ReasonCertificateRevoked, l.Reason)

	require.NoError(t, e.tracker.OnHeartbeat(ctx, device, e.clock.Now()))
	evs = e.events(t, device)
	require.Len(t, evs, 3)
	assert.Equal(t, "ONLINE", evs[2].Status, "новый сертификат — снова на связи")
	assert.Equal(t, "RECONNECT", evs[2].Reason)

	lost := uuid.New()
	require.NoError(t, e.tracker.OnCertificateRevoked(ctx, lost, e.tenants.B.ID, e.clock.Now()))
	evs = e.events(t, lost)
	require.Len(t, evs, 1, "записи нет — событие всё равно")
	assert.Equal(t, "CERTIFICATE_REVOKED", evs[0].Reason)
	assert.Equal(t, e.tenants.B.ID, evs[0].TenantID)
}

// Две реплики с координатором (10h/05, R2.5.4) делят шарды без
// пересечений и вместе обходят все: каждое замолчавшее устройство даёт
// ровно одно событие. Реплика с номером состава до входа второй узнаёт о
// потере шарда из отказа хранилища.
func TestCoordinator_TwoReplicasSplitShards(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	lease := cache.NewLease(e.rdb)
	ca := liveness.NewCoordinator(lease, "replica-a", e.clock, nil)
	cb := liveness.NewCoordinator(lease, "replica-b", e.clock, nil)
	e.sweeper.WithCoordinator(ca)
	sb := liveness.NewSweeper(e.store, e.prod, e.bound, e.clock, nil).WithCoordinator(cb)

	_, err := e.sweeper.SweepOnce(ctx) // засев; в составе одна реплика
	require.NoError(t, err)
	all, staleFence := ca.Shards()
	require.Len(t, all, domain.ShardCount)

	require.NoError(t, cb.Refresh(ctx))
	require.NoError(t, ca.Refresh(ctx))
	during, _ := ca.Shards()
	assert.Len(t, during, domain.ShardCount, "отданные шарды — ещё льготный период")
	e.clock.Advance(liveness.HandoverGrace)
	require.NoError(t, ca.Refresh(ctx))
	require.NoError(t, cb.Refresh(ctx))
	a, fa := ca.Shards()
	b, fb := cb.Shards()
	assert.Equal(t, fa, fb, "один состав — один номер")
	assert.Greater(t, fa, staleFence)
	assert.Len(t, append(slices.Clone(a), b...), domain.ShardCount)
	for _, s := range a {
		assert.NotContains(t, b, s)
	}

	devices := []uuid.UUID{e.tenants.A.DeviceIDs[0], e.tenants.B.DeviceIDs[0]}
	for _, d := range devices {
		require.NoError(t, e.tracker.OnHeartbeat(ctx, d, e.clock.Now()))
	}
	// Обе реплики обходят каждые 5 с, как Run, и продлевают аренду.
	deadline := e.clock.Now().Add(domain.HeartbeatTimeout + domain.SweepInterval)
	for !e.clock.Now().After(deadline) {
		e.clock.Advance(domain.SweepInterval)
		_, err = e.sweeper.SweepOnce(ctx)
		require.NoError(t, err)
		_, err = sb.SweepOnce(ctx)
		require.NoError(t, err)
		_, f := ca.Shards()
		require.Equal(t, fa, f, "состав не менялся")
	}
	for _, d := range devices {
		offline := 0
		for _, ev := range e.events(t, d) {
			if ev.Status == "OFFLINE" {
				offline++
			}
		}
		assert.Equal(t, 1, offline, "устройство %s: одно событие от двух реплик", d)
	}

	// Обход с номером прежнего состава отклоняется.
	_, err = e.store.ClaimExpired(ctx, b[0], e.clock.Now(), 10, staleFence)
	require.ErrorIs(t, err, liveness.ErrStaleFence)
}
