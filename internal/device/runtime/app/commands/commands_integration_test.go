//go:build integration

package commands_test

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	devicemocks "alveola/internal/device/identity/port/mocks"
	"alveola/internal/device/runtime/adapter/cache"
	"alveola/internal/device/runtime/adapter/repo"
	"alveola/internal/device/runtime/app/commands"
	"alveola/internal/device/runtime/domain"
	"alveola/internal/device/runtime/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// broker — брокер теста: запоминает публикации; subscribed — есть ли у
// топика подписчик (устройство подключено и подписалось).
type broker struct {
	mu         sync.Mutex
	subscribed bool
	published  []domain.CommandMessage
}

func (b *broker) Publish(_ context.Context, topic string, payload []byte) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.subscribed {
		return false, nil
	}
	var m domain.CommandMessage
	if err := json.Unmarshal(payload, &m); err != nil {
		return false, err
	}
	b.published = append(b.published, m)
	return true, nil
}

func (b *broker) set(subscribed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subscribed = subscribed
}

func (b *broker) messages() []domain.CommandMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]domain.CommandMessage(nil), b.published...)
}

type env struct {
	svc     *commands.Service
	tenants testkit.Tenants
	admin   *pgx.Conn
	rdb     redis.UniversalClient
	store   *cache.RedisStatusStore
	broker  *broker
	clock   *clock.Fake
	device  uuid.UUID
	tenant  uuid.UUID
	pool    *pg.Pool
	devices *devicemocks.DeviceRegistry
}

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
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Millisecond))
	events, err := inproc.OutboxPublisher(outbox.Table("runtime"), clk)
	require.NoError(t, err)
	store := cache.New(rdb)
	devices := devicemocks.NewDeviceRegistry(t)
	a := tenants.A
	devices.EXPECT().GetDevice(mock.Anything, deviceport.GetDeviceRequest{TenantID: a.ID, DeviceID: a.DeviceIDs[0]}).
		Return(deviceport.GetDeviceResponse{}, nil).Maybe()
	devices.EXPECT().GetDevice(mock.Anything, mock.Anything).
		Return(deviceport.GetDeviceResponse{}, apperr.New(apperr.NotFound, "нет устройства")).Maybe()
	// Подтверждение от устройства без записи состояния связи: организация —
	// из реестра (устройство организации B).
	devices.EXPECT().ResolveDevice(mock.Anything, deviceport.ResolveDeviceRequest{DeviceID: tenants.B.DeviceIDs[0]}).
		Return(deviceport.ResolveDeviceResponse{Valid: true, TenantID: tenants.B.ID}, nil).Maybe()
	b := &broker{}
	e := &env{tenants: tenants, admin: admin, rdb: rdb, store: store, broker: b, clock: clk, device: a.DeviceIDs[0],
		tenant: a.ID, pool: pool, devices: devices}
	e.svc = commands.New(commands.Deps{Pool: pool, Repo: repo.Commands{}, Events: events, Broker: b,
		Marks: cache.NewCommandMarks(rdb), Locator: store, Devices: devices, Clock: clk})
	require.NoError(t, store.Track(t.Context(), domain.DeviceRef{DeviceID: e.device, TenantID: e.tenant}))
	return e
}

func (e *env) enqueue(t *testing.T, interval int32, key string) port.Command {
	t.Helper()
	resp, err := e.svc.EnqueueCommand(t.Context(), port.EnqueueCommandRequest{TenantID: e.tenant, DeviceID: e.device,
		Kind: port.CommandSetTelemetryInterval, TelemetryIntervalSec: interval,
		RequestedBy: port.Actor{Type: "USER", ID: uuid.NewString()}, IdempotencyKey: key})
	require.NoError(t, err)
	return resp.Command
}

func (e *env) get(t *testing.T, id uuid.UUID) port.Command {
	t.Helper()
	resp, err := e.svc.GetCommand(t.Context(), port.GetCommandRequest{TenantID: e.tenant, CommandID: id})
	require.NoError(t, err)
	return resp.Command
}

// events — состояния событий device.command.changed команды по порядку.
func (e *env) events(t *testing.T, id uuid.UUID) []string {
	t.Helper()
	rows, err := e.admin.Query(t.Context(), `SELECT payload->>'state' FROM runtime.outbox
		WHERE topic = 'device.command.changed.v1' AND payload->>'command_id' = $1 ORDER BY created_at, id`, id.String())
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return out
}

func (e *env) online(t *testing.T) {
	t.Helper()
	_, _, _, err := e.store.Heartbeat(t.Context(), e.device, e.clock.Now(), domain.HeartbeatTimeout)
	require.NoError(t, err)
}

// TC-FR19-01, US-309: команда офлайн-устройству принята в очередь
// (ACCEPTED, событие), «применена» не достигается без подтверждения;
// устройство на связи, но не подписалось — команда ждёт и уходит со
// следующим признаком живости; подтверждение — APPLIED с моментом.
func TestCommand_TC_FR19_01(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.enqueue(t, 60, "")
	assert.Equal(t, port.CommandAccepted, c.State, "устройство офлайн")
	assert.Equal(t, int32(60), c.TelemetryIntervalSec)
	assert.Empty(t, e.broker.messages())

	e.online(t)
	require.NoError(t, e.svc.OnDeviceSeen(t.Context(), e.device))
	assert.Equal(t, port.CommandAccepted, e.get(t, c.ID).State, "подписчика ещё нет")
	e.broker.set(true)
	require.NoError(t, e.svc.OnDeviceSeen(t.Context(), e.device))
	got := e.get(t, c.ID)
	assert.Equal(t, port.CommandPublished, got.State)
	assert.False(t, got.PublishedAt.IsZero())
	require.Len(t, e.broker.messages(), 1)
	assert.Equal(t, domain.CommandMessage{CommandID: c.ID, Kind: domain.CommandSetTelemetryInterval,
		TelemetryIntervalSec: 60, ExpiresAt: c.ExpiresAt.UnixMilli()}, e.broker.messages()[0])
	require.NoError(t, e.svc.OnDeviceSeen(t.Context(), e.device))
	assert.Len(t, e.broker.messages(), 1, "без отметки признак живости в базу не ходит")

	e.clock.Advance(2 * time.Second)
	require.NoError(t, e.svc.OnAck(t.Context(), e.device, domain.CommandAck{CommandID: c.ID, Status: domain.AckApplied,
		TelemetryIntervalSec: 60}))
	got = e.get(t, c.ID)
	assert.Equal(t, port.CommandApplied, got.State)
	assert.Equal(t, e.clock.Now(), got.AppliedAt)
	require.NoError(t, e.svc.OnAck(t.Context(), e.device, domain.CommandAck{CommandID: c.ID, Status: domain.AckApplied}),
		"повтор подтверждения")
	assert.Equal(t, []string{"ACCEPTED", "PUBLISHED", "APPLIED"}, e.events(t, c.ID))

	// Чужое устройство подтвердить команду не может.
	other := e.enqueue(t, 120, "")
	require.NoError(t, e.svc.OnAck(t.Context(), e.tenants.B.DeviceIDs[0], domain.CommandAck{CommandID: other.ID,
		Status: domain.AckApplied}))
	assert.NotEqual(t, port.CommandApplied, e.get(t, other.ID).State)
}

// Устройство на связи и подписано — команда передаётся сразу при
// постановке; переход в «на связи» повторяет переданную без
// подтверждения (чистая сессия устройства её потеряла).
func TestCommand_DeliveredImmediatelyAndRepublished(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.online(t)
	e.broker.set(true)
	c := e.enqueue(t, 30, "")
	assert.Equal(t, port.CommandPublished, c.State, "ответ постановки — уже переданная")
	require.NoError(t, e.svc.OnDeviceOnline(t.Context(), e.tenant, e.device))
	assert.Len(t, e.broker.messages(), 2, "повтор при возврате на связь")
	assert.Equal(t, port.CommandPublished, e.get(t, c.ID).State)
}

// Новая команда того же вида заменяет недоставленную (FAILED SUPERSEDED):
// вернувшееся устройство не получает противоречащих команд; истечение —
// при чтении; повтор с тем же ключом — та же команда, с другим запросом —
// 409; чужое устройство — 404; вид без исполнителя — 422.
func TestCommand_SupersedeExpireIdempotency(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	first := e.enqueue(t, 60, "k1")
	again := e.enqueue(t, 60, "k1")
	assert.Equal(t, first.ID, again.ID, "повтор по ключу")
	_, err := e.svc.EnqueueCommand(t.Context(), port.EnqueueCommandRequest{TenantID: e.tenant, DeviceID: e.device,
		Kind: port.CommandSetTelemetryInterval, TelemetryIntervalSec: 90, RequestedBy: port.Actor{Type: "USER"},
		IdempotencyKey: "k1"})
	assert.Equal(t, apperr.Conflict, apperr.KindOf(err))

	second := e.enqueue(t, 120, "")
	sup := e.get(t, first.ID)
	assert.Equal(t, port.CommandFailed, sup.State)
	assert.Equal(t, domain.FailureSuperseded, sup.FailureReason)
	assert.Equal(t, []string{"ACCEPTED", "FAILED"}, e.events(t, first.ID))

	e.clock.Advance(domain.CommandTTL + time.Second)
	exp := e.get(t, second.ID)
	assert.Equal(t, port.CommandExpired, exp.State)
	list, err := e.svc.ListCommands(t.Context(), port.ListCommandsRequest{TenantID: e.tenant, DeviceID: e.device,
		Page: port.PageRequest{Limit: 1}})
	require.NoError(t, err)
	require.Len(t, list.Commands, 1)
	assert.Equal(t, second.ID, list.Commands[0].ID, "новые первыми")
	next, err := e.svc.ListCommands(t.Context(), port.ListCommandsRequest{TenantID: e.tenant, DeviceID: e.device,
		Page: port.PageRequest{Cursor: list.Page.NextCursor}})
	require.NoError(t, err)
	// Вторая страница: первая команда теста и команда фикстуры (принята до
	// теста, заменена первой).
	require.Len(t, next.Commands, 2)
	assert.Equal(t, first.ID, next.Commands[0].ID)
	assert.Equal(t, e.tenants.A.CommandIDs[0], next.Commands[1].ID)
	assert.Equal(t, domain.FailureSuperseded, next.Commands[1].FailureReason)
	assert.Empty(t, next.Page.NextCursor)

	_, err = e.svc.EnqueueCommand(t.Context(), port.EnqueueCommandRequest{TenantID: e.tenant, DeviceID: e.tenants.B.DeviceIDs[0],
		Kind: port.CommandSetTelemetryInterval, TelemetryIntervalSec: 60, RequestedBy: port.Actor{Type: "USER"}})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err), "устройство другой организации")
	_, err = e.svc.EnqueueCommand(t.Context(), port.EnqueueCommandRequest{TenantID: e.tenant, DeviceID: e.device,
		Kind: port.CommandReboot, RequestedBy: port.Actor{Type: "USER"}})
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err))
	_, err = e.svc.GetCommand(t.Context(), port.GetCommandRequest{TenantID: e.tenants.B.ID, CommandID: first.ID})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err), "команда другой организации")
}

// TC-FR19-02: команда переживает утрату хранилища состояний (и перезапуск
// пода — она в PostgreSQL): засев восстанавливает отметки, и первый же
// признак живости доставляет команду.
func TestCommand_TC_FR19_02_SurvivesStoreLoss(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.enqueue(t, 60, "")
	require.NoError(t, e.rdb.FlushDB(t.Context()).Err())
	require.NoError(t, e.store.Track(t.Context(), domain.DeviceRef{DeviceID: e.device, TenantID: e.tenant}))
	e.online(t)
	e.broker.set(true)
	require.NoError(t, e.svc.OnDeviceSeen(t.Context(), e.device))
	assert.Equal(t, port.CommandAccepted, e.get(t, c.ID).State, "отметки нет — признак в базу не идёт")
	require.NoError(t, e.svc.RestoreMarks(t.Context()))
	require.NoError(t, e.svc.OnDeviceSeen(t.Context(), e.device))
	assert.Equal(t, port.CommandPublished, e.get(t, c.ID).State)
}
