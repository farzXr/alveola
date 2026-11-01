//go:build integration

package keyshred_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	adminrepo "alveola/internal/admin/adapter/repo"
	"alveola/internal/admin/app/audit"
	"alveola/internal/admin/app/keyshred"
	"alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/baokeys"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/openbao"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

type env struct {
	pool  *pg.Pool
	admin *pgx.Conn
	keys  *crypto.TenantKeys
	clock *clock.Fake
}

func newEnv(t *testing.T) env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(pool))
	require.NoError(t, err)
	return env{pool: pool, admin: admin, keys: keys, clock: clock.NewFake(time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC))}
}

func (e env) countKeys(t *testing.T, tenant uuid.UUID) (n int) {
	t.Helper()
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT count(*) FROM platform.tenant_keys WHERE tenant_id = $1`, tenant).Scan(&n))
	return n
}

// US-707, FR-47a: ключ организации уничтожается вместе с записью журнала
// аудита — субъект, основание, заявка; шифротекст организации больше не
// открывается (ErrKeyUnavailable), ключ другой организации цел; повтор —
// без новой записи.
func TestDestroyTenantKeys_US707(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	gone, other, request := uuid.New(), uuid.New(), uuid.New()
	sealed, err := e.keys.Seal(ctx, gone, []byte("owner@example.test"), []byte("email"))
	require.NoError(t, err)
	_, err = e.keys.Seal(ctx, other, []byte("other@example.test"), []byte("email"))
	require.NoError(t, err)
	svc := keyshred.New(e.pool, adminrepo.NewAuditRepo(e.pool), e.clock, nil)

	resp, err := svc.DestroyTenantKeys(ctx, port.DestroyTenantKeysRequest{TenantID: gone, DestroyedBy: port.KeyDestroyerSystem,
		DestroyedByID: "scheduler.data_deletion", Reason: port.KeyReasonOrganizationDeletion, DataRequestID: request})
	require.NoError(t, err)
	assert.Equal(t, []int32{1}, resp.DestroyedVersions)
	require.NotEqual(t, uuid.Nil, resp.AuditID)
	assert.Zero(t, e.countKeys(t, gone))
	assert.Equal(t, 1, e.countKeys(t, other), "ключ другой организации цел")
	_, err = e.keys.Open(ctx, gone, sealed, []byte("email"))
	require.ErrorIs(t, err, crypto.ErrKeyUnavailable, "шифротекст организации нечитаем")
	operators, err := adminrepo.NewAuditReader(e.pool).Query(ctx, audit.Filter{TenantID: gone, Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, operators, "запись саги (SYSTEM) — не действие оператора: в журнал консоли не выдаётся")

	var (
		actorType, actorID, action, target, reason, phase, outcome string
		correlation                                                uuid.UUID
		occurred                                                   time.Time
	)
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT actor_type, actor_id, action, target_id, reason_code, phase, outcome, correlation_id, occurred_at
		FROM audit.audit_log WHERE audit_id = $1 AND tenant_id = $2`, resp.AuditID, gone).
		Scan(&actorType, &actorID, &action, &target, &reason, &phase, &outcome, &correlation, &occurred))
	assert.Equal(t, []string{"SYSTEM", "scheduler.data_deletion", "TENANT_KEYS_DESTROYED", gone.String(),
		"ORGANIZATION_DELETION_REQUEST", "SINGLE", "SUCCEEDED"}, []string{actorType, actorID, action, target, reason, phase, outcome})
	assert.Equal(t, request, correlation, "основание — заявка на удаление")
	assert.True(t, occurred.Equal(e.clock.Now()))

	again, err := svc.DestroyTenantKeys(ctx, port.DestroyTenantKeysRequest{TenantID: gone, DestroyedBy: port.KeyDestroyerOperator,
		DestroyedByID: uuid.NewString(), Reason: port.KeyReasonRestoreReplay, DataRequestID: request})
	require.NoError(t, err)
	assert.Equal(t, port.DestroyTenantKeysResponse{}, again, "ключей нет — записи нет")
	var entries int
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT count(*) FROM audit.audit_log WHERE tenant_id = $1`, gone).Scan(&entries))
	assert.Equal(t, 1, entries)

	for _, bad := range []port.DestroyTenantKeysRequest{
		{DestroyedBy: port.KeyDestroyerSystem, DestroyedByID: "x", Reason: port.KeyReasonRestoreReplay, DataRequestID: request},
		{TenantID: other, DestroyedBy: "USER", DestroyedByID: "x", Reason: port.KeyReasonRestoreReplay, DataRequestID: request},
		{TenantID: other, DestroyedBy: port.KeyDestroyerSystem, Reason: port.KeyReasonRestoreReplay, DataRequestID: request},
		{TenantID: other, DestroyedBy: port.KeyDestroyerSystem, DestroyedByID: "x", Reason: "WHIM", DataRequestID: request},
		{TenantID: other, DestroyedBy: port.KeyDestroyerSystem, DestroyedByID: "x", Reason: port.KeyReasonRestoreReplay},
	} {
		_, err := svc.DestroyTenantKeys(ctx, bad)
		assert.True(t, apperr.Is(err, apperr.Invalid), "%+v", bad)
	}
	assert.Equal(t, 1, e.countKeys(t, other))
}

// failingAudit — журнал аудита, отказывающий в записи.
type failingAudit struct{}

func (failingAudit) AppendTx(context.Context, pgx.Tx, audit.Entry) error {
	return errors.New("журнал недоступен")
}

func (failingAudit) AppendTxOnce(context.Context, pgx.Tx, audit.Entry) error {
	return errors.New("журнал недоступен")
}

// Уничтожение и запись журнала — одна транзакция: журнал отказал — ключ
// цел (уничтожения без записи не бывает).
func TestDestroyTenantKeys_AtomicWithAudit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant := uuid.New()
	_, err := e.keys.Seal(t.Context(), tenant, []byte("x"), nil)
	require.NoError(t, err)
	_, err = keyshred.New(e.pool, failingAudit{}, e.clock, nil).DestroyTenantKeys(t.Context(), port.DestroyTenantKeysRequest{
		TenantID: tenant, DestroyedBy: port.KeyDestroyerSystem, DestroyedByID: "scheduler.data_deletion",
		Reason: port.KeyReasonOrganizationDeletion, DataRequestID: uuid.New()})
	require.ErrorContains(t, err, "журнал недоступен")
	assert.Equal(t, 1, e.countKeys(t, tenant), "ключ не уничтожен без записи журнала")
}

// failingVault — ключи в OpenBao, стирание которых отказывает: сбой между
// записью журнала и стиранием.
type failingVault struct{ *baokeys.Store }

func (failingVault) Destroy(context.Context, uuid.UUID) error {
	return errors.New("OpenBao недоступен")
}

// TC-KEYS-03. Ключи в OpenBao (R2.1.4): у организации версия 1 ещё в
// platform.tenant_keys (до переноса) и версия 2 — в OpenBao. Журнал
// отказал — не уничтожено ничего. Сбой стирания после записи журнала —
// запись одна, повтор шага стирает обе версии под той же записью;
// шифротексты обеих версий нечитаемы; третий вызов — пустой ответ.
func TestDestroyTenantKeys_OpenBaoRetryWritesOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	baoCfg := testkit.OpenBao(t)
	bao, err := openbao.New(baoCfg)
	require.NoError(t, err)
	vault := baokeys.New(bao.KV(baoCfg.KeysMount), pgkeys.New(e.pool))
	tenant, request := uuid.New(), uuid.New()
	v1, err := e.keys.Seal(ctx, tenant, []byte("owner@example.test"), []byte("email"))
	require.NoError(t, err)
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, vault)
	require.NoError(t, err)
	version, err := keys.Rotate(ctx, tenant)
	require.NoError(t, err)
	require.Equal(t, int32(2), version)
	v2, err := keys.Seal(ctx, tenant, []byte("owner@example.test"), []byte("email"))
	require.NoError(t, err)
	req := port.DestroyTenantKeysRequest{TenantID: tenant, DestroyedBy: port.KeyDestroyerSystem,
		DestroyedByID: "scheduler.data_deletion", Reason: port.KeyReasonOrganizationDeletion, DataRequestID: request}
	entries := func() (n int) {
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT count(*) FROM audit.audit_log WHERE tenant_id = $1`, tenant).Scan(&n))
		return n
	}

	_, err = keyshred.New(e.pool, failingAudit{}, e.clock, vault).DestroyTenantKeys(ctx, req)
	require.ErrorContains(t, err, "журнал недоступен")
	assert.Equal(t, 1, e.countKeys(t, tenant), "версия в базе цела")
	vs, err := vault.Versions(ctx, tenant)
	require.NoError(t, err)
	assert.Equal(t, []int32{2}, vs, "версия в OpenBao цела")

	repo := adminrepo.NewAuditRepo(e.pool)
	_, err = keyshred.New(e.pool, repo, e.clock, failingVault{vault}).DestroyTenantKeys(ctx, req)
	require.ErrorContains(t, err, "OpenBao недоступен")
	assert.Equal(t, 1, entries(), "запись журнала — до стирания")
	assert.Zero(t, e.countKeys(t, tenant), "версия в базе уничтожена вместе с записью")

	resp, err := keyshred.New(e.pool, repo, e.clock, vault).DestroyTenantKeys(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, []int32{2}, resp.DestroyedVersions)
	assert.Equal(t, 1, entries(), "повтор — под той же записью")
	var recorded uuid.UUID
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT audit_id FROM audit.audit_log WHERE tenant_id = $1`, tenant).Scan(&recorded))
	assert.Equal(t, recorded, resp.AuditID)
	vs, err = vault.Versions(ctx, tenant)
	require.NoError(t, err)
	assert.Empty(t, vs)
	for _, sealed := range [][]byte{v1, v2} {
		_, err = keys.Open(ctx, tenant, sealed, []byte("email"))
		require.ErrorIs(t, err, crypto.ErrKeyUnavailable)
	}

	again, err := keyshred.New(e.pool, repo, e.clock, vault).DestroyTenantKeys(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, port.DestroyTenantKeysResponse{}, again)
	assert.Equal(t, 1, entries())
}
