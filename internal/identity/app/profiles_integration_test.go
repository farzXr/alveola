//go:build integration

package app_test

import (
	"context"
	"os"
	"sync"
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
	// accounts — учётные записи поставщика идентичности (подмена).
	accounts *fakeAccounts
}

// fakeAccounts — erasure.Accounts: учётные записи с атрибутом
// организации и удалённые, удалённые провайдеры организаций (R1.8.3).
type fakeAccounts struct {
	mu        sync.Mutex
	byTenant  map[uuid.UUID][]domain.Account
	deleted   map[string]bool
	providers []string
}

func (f *fakeAccounts) FindByTenant(_ context.Context, tenantID uuid.UUID) ([]domain.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.Account
	for _, a := range f.byTenant[tenantID] {
		if !f.deleted[a.ID] {
			out = append(out, a)
		}
	}
	return out, nil
}

func (f *fakeAccounts) DeleteUser(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted[id] = true
	return nil
}

func (f *fakeAccounts) DeleteIdentityProvider(_ context.Context, alias string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.providers = append(f.providers, alias)
	return nil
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
	// Восстановление доступа в этих тестах не вызывается; учётные записи
	// поставщика — подменой (удаление данных организации, R1.5.3).
	accounts := &fakeAccounts{deleted: map[string]bool{}}
	return &env{db: db, pool: pool, clock: clk, emails: emails, accounts: accounts,
		svc: app.New(pool, repo.NewProfileRepo(), emails, nil, accounts, clk)}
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

// FR-47 (R1.5.3): DeleteByTenant удаляет учётные записи организации у
// поставщика — и с атрибутом организации (участник без профиля), и с
// профилем в ней — и профили организации; профили и учётные записи
// другой организации не затронуты; повтор — нечего удалять.
func TestDeleteByTenant_FR47(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	gone, other := uuid.New(), uuid.New()
	withProfile, otherUser, noProfile := uuid.New(), uuid.New(), uuid.New()
	for _, p := range []struct{ user, tenant uuid.UUID }{{withProfile, gone}, {otherUser, other}} {
		_, err := e.svc.ResolveSubject(ctx, port.ResolveSubjectRequest{IdpSubjectID: p.user.String(),
			Email: p.user.String() + "@example.test", GivenName: "Тест", TenantID: p.tenant})
		require.NoError(t, err)
	}
	e.accounts.byTenant = map[uuid.UUID][]domain.Account{
		gone:  {{ID: withProfile.String(), TenantID: gone}, {ID: noProfile.String(), TenantID: gone}},
		other: {{ID: otherUser.String(), TenantID: other}},
	}
	// Настройки федерации обеих организаций (R1.8.3).
	for _, tenant := range []uuid.UUID{gone, other} {
		require.NoError(t, e.pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
			now := e.clock.Now()
			return repo.NewSSORepo().Save(ctx, tx, domain.SSOConfig{TenantID: tenant, Protocol: domain.SSOProtocolSAML,
				MetadataURL: "https://idp.example.test/saml", AllowedEmailDomains: []string{"example.test"},
				Status: domain.SSOPendingVerification, CreatedAt: now, UpdatedAt: now})
		}))
	}

	resp, err := e.svc.DeleteByTenant(ctx, port.DeleteByTenantRequest{TenantID: gone, DataRequestID: uuid.New()})
	require.NoError(t, err)
	assert.Equal(t, port.DeleteByTenantResponse{DeletedProfiles: 1, DeletedIdpUsers: 2}, resp)
	assert.Equal(t, map[string]bool{withProfile.String(): true, noProfile.String(): true}, e.accounts.deleted)
	assert.Equal(t, []string{"sso-" + gone.String()}, e.accounts.providers, "провайдер организации удалён из realm")
	count := func(tenant uuid.UUID, table string) (n int) {
		require.NoError(t, e.pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n)
		}))
		return n
	}
	assert.Zero(t, count(gone, "profiles.profiles"))
	assert.Equal(t, 1, count(other, "profiles.profiles"), "профиль другой организации")
	assert.Zero(t, count(gone, "profiles.sso_configs"), "настройки федерации удалены")
	assert.Equal(t, 1, count(other, "profiles.sso_configs"), "настройки другой организации")

	resp, err = e.svc.DeleteByTenant(ctx, port.DeleteByTenantRequest{TenantID: gone, DataRequestID: uuid.New()})
	require.NoError(t, err)
	assert.Equal(t, port.DeleteByTenantResponse{}, resp, "повтор: удалять нечего")
	_, err = e.svc.DeleteByTenant(ctx, port.DeleteByTenantRequest{})
	assert.True(t, apperr.Is(err, apperr.Invalid))
}
