//go:build integration

package preferences_test

import (
	"bytes"
	"context"
	"os"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/preferences"
	"alveola/internal/notification/domain"
	"alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

type env struct {
	svc    *preferences.Service
	pool   *pg.Pool
	admin  *pgx.Conn
	tenant uuid.UUID
	user   uuid.UUID
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 8})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return &env{svc: preferences.New(pool, repo.NewPreferences(), repo.NewChannels(), clock.System{}), pool: pool,
		admin: admin, tenant: uuid.New(), user: uuid.New()}
}

// verifiedPush заводит пользователю подтверждённую подписку push (строка
// канала напрямую: шифрование адреса здесь не проверяется).
func (e *env) verifiedPush(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := e.admin.Exec(t.Context(), `
		INSERT INTO notifications.contact_channels (channel_id, user_id, tenant_id, channel, push_provider,
			address_ciphertext, address_hmac, address_masked, verification_status, verified_at)
		VALUES ($1, $2, $3, 'PUSH', 'WEBPUSH', '\x01', $4, 'push/…0001', 'VERIFIED', now())`,
		id, e.user, e.tenant, bytes.Repeat([]byte{byte(id[0])}, 32))
	require.NoError(t, err)
	return id
}

func (e *env) get(t *testing.T) port.ChannelPreferences {
	t.Helper()
	resp, err := e.svc.GetChannelPreferences(t.Context(), port.GetChannelPreferencesRequest{TenantID: e.tenant, UserID: e.user})
	require.NoError(t, err)
	return resp.Preferences
}

var all = []string{port.PreferenceFieldChannels, port.PreferenceFieldDoNotDisturb, port.PreferenceFieldCriticalChannel}

func (e *env) set(t *testing.T, p port.ChannelPreferences, ifMatch string) (port.ChannelPreferences, error) {
	t.Helper()
	resp, err := e.svc.SetChannelPreferences(t.Context(), port.SetChannelPreferencesRequest{TenantID: e.tenant,
		UserID: e.user, Preferences: p, UpdateMask: all, IfMatch: ifMatch})
	return resp.Preferences, err
}

// US-604, FR-28, FR-30: не настраивал — значения по умолчанию (почта и
// push, окна нет, критические — почтой) с версией; изменение по версии
// сохраняется и читается обратно с новой версией; изменение по прежней
// версии — PreconditionFailed. Окно хранится в местном времени с поясом.
func TestPreferences_US604_DefaultsAndVersionedUpdate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	def := e.get(t)
	assert.Equal(t, []port.Channel{port.ChannelEmail, port.ChannelPush}, def.Channels)
	assert.Nil(t, def.DoNotDisturb)
	assert.Equal(t, port.ChannelEmail, def.CriticalChannelDuringDND)
	require.NotEmpty(t, def.ETag)

	e.verifiedPush(t)
	saved, err := e.set(t, port.ChannelPreferences{Channels: []port.Channel{port.ChannelEmail},
		DoNotDisturb:             &port.DoNotDisturbWindow{From: "22:00", To: "07:00", Timezone: "Europe/Moscow"},
		CriticalChannelDuringDND: port.ChannelPush}, def.ETag)
	require.NoError(t, err)
	assert.NotEqual(t, def.ETag, saved.ETag)
	got := e.get(t)
	assert.Equal(t, saved, got)
	assert.Equal(t, &port.DoNotDisturbWindow{From: "22:00", To: "07:00", Timezone: "Europe/Moscow"}, got.DoNotDisturb)
	assert.Equal(t, port.ChannelPush, got.CriticalChannelDuringDND)

	_, err = e.set(t, port.ChannelPreferences{Channels: []port.Channel{port.ChannelEmail, port.ChannelPush}}, def.ETag)
	require.True(t, apperr.Is(err, apperr.PreconditionFailed), "изменение по устаревшей версии: %v", err)
	assert.Equal(t, got, e.get(t), "не изменилось")

	off, err := e.set(t, port.ChannelPreferences{Channels: []port.Channel{port.ChannelEmail}}, got.ETag)
	require.NoError(t, err)
	assert.Nil(t, off.DoNotDisturb, "окно снято")
	assert.Equal(t, port.ChannelEmail, off.CriticalChannelDuringDND, "пустой канал критических — почта")
}

// Канал без подтверждённого контакта — BadRequest (контракт: 400):
// включённый push без подписки, канал критических в окне — push без
// подписки, SMS (контактов этого вида на R1 нет). Неизвестный пояс, окно
// нулевой длины, время не «ЧЧ:ММ», неизвестный канал — Invalid с полем.
// Без окна канал критических не используется и подписки не требует.
func TestPreferences_Rejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	etag := e.get(t).ETag
	window := &port.DoNotDisturbWindow{From: "22:00", To: "07:00", Timezone: "UTC"}
	for name, p := range map[string]port.ChannelPreferences{
		"push без подписки":       {Channels: []port.Channel{port.ChannelEmail, port.ChannelPush}},
		"критические push в окне": {Channels: []port.Channel{port.ChannelEmail}, DoNotDisturb: window, CriticalChannelDuringDND: port.ChannelPush},
		"SMS без номера":          {Channels: []port.Channel{port.ChannelSMS}},
		"критические SMS в окне":  {Channels: []port.Channel{}, DoNotDisturb: window, CriticalChannelDuringDND: port.ChannelSMS},
	} {
		_, err := e.set(t, p, etag)
		require.True(t, apperr.Is(err, apperr.BadRequest), "%s: %v", name, err)
		assert.Contains(t, apperr.DetailOf(err), "нет подтверждённого контакта", name)
	}
	for pointer, p := range map[string]port.ChannelPreferences{
		"/doNotDisturb/timezone": {DoNotDisturb: &port.DoNotDisturbWindow{From: "22:00", To: "07:00", Timezone: "Mars/Olympus"}},
		"/doNotDisturb/to":       {DoNotDisturb: &port.DoNotDisturbWindow{From: "22:00", To: "22:00", Timezone: "UTC"}},
		"/doNotDisturb/from":     {DoNotDisturb: &port.DoNotDisturbWindow{From: "25:00", To: "07:00", Timezone: "UTC"}},
		"/channels":              {Channels: []port.Channel{"FAX"}},
	} {
		_, err := e.set(t, p, etag)
		require.True(t, apperr.Is(err, apperr.Invalid), "%s: %v", pointer, err)
		assert.Equal(t, pointer, apperr.ViolationsOf(err)[0].Pointer)
	}
	saved, err := e.set(t, port.ChannelPreferences{Channels: []port.Channel{port.ChannelEmail},
		CriticalChannelDuringDND: port.ChannelPush}, etag)
	require.NoError(t, err, "без окна канал критических подписки не требует")
	assert.Equal(t, port.ChannelPush, saved.CriticalChannelDuringDND)
}

// Два одновременных изменения по одной версии — ровно одно сохраняется,
// второе — PreconditionFailed: сверка версии и запись сериализованы
// консультативной блокировкой и тогда, когда строки ещё нет.
func TestPreferences_ConcurrentUpdatesOneWins(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	etag := e.get(t).ETag
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, chs := range [][]port.Channel{{port.ChannelEmail}, {}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.set(t, port.ChannelPreferences{Channels: chs}, etag)
		}()
	}
	wg.Wait()
	ok, stale := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case apperr.Is(err, apperr.PreconditionFailed):
			stale++
		default:
			t.Fatalf("неожиданная ошибка: %v", err)
		}
	}
	assert.Equal(t, 1, ok)
	assert.Equal(t, 1, stale)
}

// Исключение участника (RevokeUser) удаляет его предпочтения вместе с
// каналами («удаление его настроек»); предпочтения другого пользователя
// остаются.
func TestPreferences_RemovedWithUserChannels(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, err := e.set(t, port.ChannelPreferences{Channels: []port.Channel{port.ChannelEmail}}, e.get(t).ETag)
	require.NoError(t, err)
	other := &env{svc: e.svc, pool: e.pool, admin: e.admin, tenant: e.tenant, user: uuid.New()}
	_, err = other.set(t, port.ChannelPreferences{Channels: []port.Channel{}}, other.get(t).ETag)
	require.NoError(t, err)

	m := channels.New(channels.Deps{Pool: e.pool, Repo: repo.NewChannels(), Clock: clock.System{},
		Preferences: repo.NewPreferences()})
	_, err = m.RevokeUser(t.Context(), e.tenant, e.user)
	require.NoError(t, err)
	var n int
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT count(*) FROM notifications.notification_preferences WHERE user_id = $1`,
		e.user).Scan(&n))
	assert.Zero(t, n, "настройки исключённого удалены")
	assert.Equal(t, []port.Channel{}, other.get(t).Channels, "чужие не тронуты")
	assert.Equal(t, []domain.Channel{domain.ChannelEmail, domain.ChannelPush}, e.get(t).Channels, "снова по умолчанию")
}
