//go:build integration

package app_test

import (
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/identity/adapter/repo"
	"alveola/internal/identity/app"
	identityprofiles "alveola/internal/identity/app/profiles"
	"alveola/internal/identity/domain"
	"alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

type env struct {
	db     testkit.PostgresDB
	pool   *pg.Pool
	clock  *clock.Fake
	emails *crypto.Field
	svc    *app.Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	clk := clock.NewFake(time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC))
	// Адрес профиля — шифротекстом ключом организации (R0.10.8).
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(pool))
	require.NoError(t, err)
	emails := crypto.NewField(keys, nil, domain.EmailField)
	// Восстановление доступа в этих тестах не вызывается.
	return &env{db: db, pool: pool, clock: clk, emails: emails,
		svc: app.New(pool, repo.NewProfileRepo(), emails, nil, clk)}
}

// Первый вход пользователя организации создаёт профиль (just-in-time),
// следующий — обновляет проекцию: почту, её подтверждение, имя; дата
// создания не меняется (10g/03).
func TestResolveSubject_CreatesThenRefreshes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	sub, tenant := uuid.New(), uuid.New()
	req := port.ResolveSubjectRequest{
		IdpSubjectID: sub.String(), Email: "Owner@Example.Test", GivenName: "Анна Смирнова", TenantID: tenant,
	}
	first, err := e.svc.ResolveSubject(ctx, req)
	require.NoError(t, err)
	assert.True(t, first.Created)
	assert.Equal(t, tenant, first.TenantID)
	assert.Equal(t, sub, first.Profile.UserID)
	assert.Equal(t, "owner@example.test", first.Profile.Email)
	assert.False(t, first.Profile.EmailVerified)

	e.clock.Advance(time.Hour)
	req.EmailVerified, req.GivenName = true, "Анна Петрова"
	second, err := e.svc.ResolveSubject(ctx, req)
	require.NoError(t, err)
	assert.False(t, second.Created)
	assert.True(t, second.Profile.EmailVerified, "подтверждение адреса отражено")
	assert.Equal(t, "Анна Петрова", second.Profile.DisplayName)
	assert.Equal(t, first.Profile.CreatedAt, second.Profile.CreatedAt)

	var sealed []byte
	require.NoError(t, e.pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
		var n int
		var synced time.Time
		require.NoError(t, tx.QueryRow(ctx, `SELECT count(*), max(synced_at) FROM profiles.profiles`).Scan(&n, &synced))
		require.NoError(t, tx.QueryRow(ctx, `SELECT email_ciphertext FROM profiles.profiles WHERE user_id = $1`, sub).
			Scan(&sealed))
		assert.Equal(t, 1, n, "один профиль на пользователя")
		assert.Equal(t, e.clock.Now(), synced.UTC())
		return nil
	}))
	// US-611, FR-28c: адрес в строке — только шифротекстом ключом
	// организации (открытой колонки нет с R0.10.8); он открывается полем
	// адреса профиля этой строки.
	assert.NotContains(t, string(sealed), "owner@example.test")
	email, err := e.emails.Open(ctx, tenant, sub, sealed)
	require.NoError(t, err)
	assert.Equal(t, "owner@example.test", email)
}

// Пользователь без организации профиля не получает: ответ — проекция
// утверждений, в базу ничего не пишется (профилю нужна организация).
func TestResolveSubject_WithoutTenant(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sub := uuid.New()
	resp, err := e.svc.ResolveSubject(t.Context(), port.ResolveSubjectRequest{IdpSubjectID: sub.String(), Email: "a@example.test"})
	require.NoError(t, err)
	assert.False(t, resp.Created)
	assert.Equal(t, uuid.Nil, resp.TenantID)
	assert.Equal(t, sub, resp.Profile.UserID)

	_, err = e.svc.ResolveSubject(t.Context(), port.ResolveSubjectRequest{IdpSubjectID: "not-a-uuid"})
	assert.True(t, apperr.Is(err, apperr.Invalid))
}

// Профиль принадлежит одной организации: вход с токеном другой
// организации профиль не переносит — 409, а строка не меняется (RLS).
func TestResolveSubject_OtherTenantConflicts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sub := uuid.New()
	_, err := e.svc.ResolveSubject(t.Context(), port.ResolveSubjectRequest{IdpSubjectID: sub.String(), TenantID: uuid.New(), Email: "a@example.test"})
	require.NoError(t, err)
	_, err = e.svc.ResolveSubject(t.Context(), port.ResolveSubjectRequest{IdpSubjectID: sub.String(), TenantID: uuid.New(), Email: "b@example.test"})
	assert.True(t, apperr.Is(err, apperr.Conflict), "%v", err)
}

// Обезличивание профиля исключённого участника (R0.4.8; 10g/07,
// anonymizeRule): почта и имя затёрты, статус ANONYMIZED с отметкой
// времени; повтор ничего не меняет; следующий вход по ещё действующему
// токену профиль не восстанавливает; профиля нет — успех.
func TestAnonymize(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	profiles := identityprofiles.New(e.pool, repo.NewProfileRepo(), nil, e.clock)
	sub, tenant := uuid.New(), uuid.New()
	req := port.ResolveSubjectRequest{IdpSubjectID: sub.String(), Email: "member@example.test", GivenName: "Пётр", TenantID: tenant}
	_, err := e.svc.ResolveSubject(ctx, req)
	require.NoError(t, err)

	e.clock.Advance(time.Hour)
	removedAt := e.clock.Now()
	require.NoError(t, profiles.Anonymize(ctx, tenant, sub))
	e.clock.Advance(time.Hour)
	require.NoError(t, profiles.Anonymize(ctx, tenant, sub), "повтор")
	_, err = e.svc.ResolveSubject(ctx, req)
	require.Error(t, err, "обезличенный профиль из утверждений не восстанавливается")

	require.NoError(t, e.pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
		var (
			email  []byte
			name   *string
			status string
			at     time.Time
		)
		require.NoError(t, tx.QueryRow(ctx, `SELECT email_ciphertext, display_name, status, anonymized_at FROM profiles.profiles
			WHERE user_id = $1`, sub).Scan(&email, &name, &status, &at))
		assert.Nil(t, email)
		assert.Nil(t, name)
		assert.Equal(t, "ANONYMIZED", status)
		assert.Equal(t, removedAt, at.UTC(), "отметка — первого обезличивания")
		return nil
	}))
	require.NoError(t, profiles.Anonymize(ctx, tenant, uuid.New()), "профиля нет")
}
