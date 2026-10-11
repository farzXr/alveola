//go:build integration

package repo

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/admin/adapter/repo/dberrors"
	"alveola/internal/admin/app/audit"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

type fixture struct {
	db   testkit.PostgresDB
	pool *pg.Pool
	repo *AuditRepo
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	return fixture{db: db, pool: pool, repo: NewAuditRepo(pool)}
}

func connect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close(context.Background())) })
	return conn
}

func entry(tenant uuid.UUID) audit.Entry {
	return audit.Entry{
		AuditID:               uuid.New(),
		TenantID:              tenant,
		TenantNameCiphertext:  []byte{0x01, 0x02},
		Actor:                 audit.Actor{Type: audit.ActorPlatformOperator, ID: "op-7"},
		Action:                "TENANT_BLOCKED",
		TargetType:            "tenant",
		TargetID:              tenant.String(),
		ReasonCode:            "NON_PAYMENT",
		BeforeStateCiphertext: json.RawMessage(`{"kid":"k1","ct":"AAEC"}`),
		Phase:                 audit.PhaseSingle,
		Outcome:               audit.OutcomeSucceeded,
		OccurredAt:            time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC),
	}
}

func pgErr(err error) *pgconn.PgError {
	var e *pgconn.PgError
	if errors.As(err, &e) {
		return e
	}
	return nil
}

// Запись добавляется ролью alveola_audit_writer и читается целиком.
func TestAuditRepo_Append(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tenant := uuid.New()
	e := entry(tenant)
	require.NoError(t, f.repo.Append(t.Context(), e))

	admin := connect(t, f.db.AdminDSN)
	var (
		gotTenant  uuid.UUID
		actorType  string
		actorID    string
		phase      string
		outcome    *string
		before     json.RawMessage
		after      *json.RawMessage
		occurredAt time.Time
		nameCipher []byte
	)
	require.NoError(t, admin.QueryRow(t.Context(), `
		SELECT tenant_id, actor_type, actor_id, phase, outcome, before_state_ciphertext,
		       after_state_ciphertext, occurred_at, tenant_name_ciphertext
		FROM audit.audit_log WHERE audit_id = $1`, e.AuditID).Scan(
		&gotTenant, &actorType, &actorID, &phase, &outcome, &before, &after, &occurredAt, &nameCipher))
	assert.Equal(t, tenant, gotTenant)
	assert.Equal(t, "PLATFORM_OPERATOR", actorType)
	assert.Equal(t, "op-7", actorID)
	assert.Equal(t, "SINGLE", phase)
	require.NotNil(t, outcome)
	assert.Equal(t, "SUCCEEDED", *outcome)
	assert.JSONEq(t, `{"kid":"k1","ct":"AAEC"}`, string(before))
	assert.Nil(t, after, "отсутствующее состояние — NULL")
	assert.True(t, occurredAt.Equal(e.OccurredAt))
	assert.Equal(t, []byte{0x01, 0x02}, nameCipher)

	// Двухфазная запись: начало без исхода, завершение — второй записью.
	corr := uuid.New()
	begin := entry(tenant)
	begin.Phase, begin.Outcome, begin.CorrelationID = audit.PhaseBegin, "", corr
	require.NoError(t, f.repo.Append(t.Context(), begin))
	done := entry(tenant)
	done.Phase, done.Outcome, done.CorrelationID = audit.PhaseComplete, audit.OutcomeFailed, corr
	require.NoError(t, f.repo.Append(t.Context(), done))
	var n int
	require.NoError(t, admin.QueryRow(t.Context(),
		`SELECT count(*) FROM audit.audit_log WHERE correlation_id = $1`, corr).Scan(&n))
	assert.Equal(t, 2, n)

	// Действие уровня платформы — без организации.
	platform := entry(uuid.Nil)
	require.NoError(t, f.repo.Append(t.Context(), platform))
	var nullTenant bool
	require.NoError(t, admin.QueryRow(t.Context(),
		`SELECT tenant_id IS NULL FROM audit.audit_log WHERE audit_id = $1`, platform.AuditID).Scan(&nullTenant))
	assert.True(t, nullTenant)
}

func TestAuditRepo_RejectsInvalidEntry(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	e := entry(uuid.New())
	e.Phase = audit.PhaseBegin // с исходом — нарушение
	err := f.repo.Append(t.Context(), e)
	assert.ErrorIs(t, err, audit.ErrInvalidEntry)
}

// Ограничения CHECK таблицы — вторая линия после Validate: запись в обход
// репозитория с нарушением правил отвергается базой.
func TestAuditLog_CheckConstraints(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	insert := func(actorType, phase string, outcome *string, corr *uuid.UUID) error {
		return f.pool.AuditPool().InTx(t.Context(), func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `
				INSERT INTO audit.audit_log (audit_id, actor_type, actor_id, action, target_type,
				                             target_id, reason_code, phase, outcome, correlation_id)
				VALUES ($1, $2, 'op', 'TENANT_BLOCKED', 'tenant', 't', 'R', $3, $4, $5)`,
				uuid.New(), actorType, phase, outcome, corr)
			return err
		})
	}
	ok := "SUCCEEDED"
	corr := uuid.New()
	require.NoError(t, insert("SYSTEM", "SINGLE", &ok, nil))
	// Ошибки Bob сопоставляются методом Is константы: errors.Is с
	// константой первым аргументом (вариант из документации Bob)
	// отвергает staticcheck (SA1032), а с обычным порядком не работает.
	assert.True(t, dberrors.ErrCheckConstraint.Is(insert("ROBOT", "SINGLE", &ok, nil)), "неизвестный тип субъекта")
	assert.True(t, dberrors.ErrCheckConstraint.Is(insert("USER", "BEGIN", &ok, &corr)), "начало с исходом")
	assert.True(t, dberrors.ErrCheckConstraint.Is(insert("USER", "COMPLETE", &ok, nil)), "завершение без correlation_id")
}

// Результат задачи R0.2.7: изменение, удаление и опустошение журнала
// отклоняются для всех ролей — правами (42501), а для
// суперпользователя, которого права не ограничивают, — триггером.
func TestAuditLog_IsImmutable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tenant := uuid.New()
	e := entry(tenant)
	require.NoError(t, f.repo.Append(t.Context(), e))

	statements := map[string]string{
		"UPDATE":   `UPDATE audit.audit_log SET reason_code = 'ПОДМЕНА'`,
		"DELETE":   `DELETE FROM audit.audit_log`,
		"TRUNCATE": `TRUNCATE audit.audit_log`,
	}

	// Рабочая роль (с контекстом организации — записи видны ей), роли
	// записи и чтения журнала — через тот же пул приложения.
	asApp := func(stmt string) error {
		return f.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), stmt)
			return err
		})
	}
	asWriter := func(stmt string) error {
		return f.pool.AuditPool().InTx(t.Context(), func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), stmt)
			return err
		})
	}
	asReader := func(stmt string) error {
		// И-9 tenant-isolation.md: роль чтения журнала изменять его не может.
		return f.pool.InSystemTx(t.Context(), pg.RoleAuditReader, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), stmt)
			return err
		})
	}
	owner := connect(t, f.db.OwnerDSN)
	asOwner := func(stmt string) error {
		_, err := owner.Exec(t.Context(), stmt)
		return err
	}

	for name, stmt := range statements {
		for role, exec := range map[string]func(string) error{
			"alveola (рабочая роль)": asApp,
			"alveola_audit_writer":   asWriter,
			"alveola_audit_reader":   asReader,
			"alveola_owner":          asOwner,
		} {
			err := exec(stmt)
			if e := pgErr(err); assert.NotNil(t, e, "%s под %s не отклонён", name, role) {
				assert.Equal(t, "42501", e.Code, "%s под %s: %v", name, role, err)
			}
		}
	}

	// Суперпользователь обходит права, но не триггер.
	admin := connect(t, f.db.AdminDSN)
	for name, stmt := range statements {
		_, err := admin.Exec(t.Context(), stmt)
		e := pgErr(err)
		if assert.NotNil(t, e, "%s под суперпользователем не отклонён", name) {
			assert.Equal(t, "P0001", e.Code)
			assert.Contains(t, e.Message, "audit_log is append-only: "+name)
		}
	}

	// Ошибочная выдача прав будущей миграцией: владелец вернул себе
	// UPDATE и DELETE. Запрос проходит проверку прав, но строк не меняет:
	// FORCE ROW LEVEL SECURITY подчиняет владельца политикам, а политики
	// изменения нет ни у одной роли. Суперпользователя, для которого RLS
	// не действует, останавливает триггер (проверено выше).
	_, err := owner.Exec(t.Context(), `GRANT UPDATE, DELETE ON audit.audit_log TO alveola_owner`)
	require.NoError(t, err)
	for _, stmt := range []string{statements["UPDATE"], statements["DELETE"]} {
		tag, err := owner.Exec(t.Context(), stmt)
		require.NoError(t, err)
		assert.Zero(t, tag.RowsAffected(), "%s: строки скрыты от владельца политикой", stmt)
	}

	var reason string
	require.NoError(t, admin.QueryRow(t.Context(),
		`SELECT reason_code FROM audit.audit_log WHERE audit_id = $1`, e.AuditID).Scan(&reason))
	assert.Equal(t, "NON_PAYMENT", reason, "запись не изменилась")
}

// Роль записи не читает журнал; рабочая роль видит только записи своей
// организации (TC-FR35-03).
func TestAuditLog_ReadAccess(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := uuid.New(), uuid.New()
	for _, tenant := range []uuid.UUID{a, b, uuid.Nil} {
		require.NoError(t, f.repo.Append(t.Context(), entry(tenant)))
	}

	err := f.pool.AuditPool().InTx(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `SELECT count(*) FROM audit.audit_log`)
		return err
	})
	assert.Equal(t, "42501", pgErr(err).Code, "роль записи не читает журнал")

	require.NoError(t, f.pool.InTenantTx(t.Context(), a, func(tx pgx.Tx) error {
		rows, err := tx.Query(t.Context(), `SELECT tenant_id FROM audit.audit_log`)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		assert.Equal(t, []uuid.UUID{a}, ids, "только записи своей организации, без уровня платформы")
		return err
	}))
}
