//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/admin/adapter/repo"
	"alveola/internal/admin/app"
	"alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

type env struct {
	db    testkit.PostgresDB
	clock *clock.Fake
	svc   *app.Service
	admin *pgx.Conn
}

// newEnv — модуль admin над настоящей базой: запись ролью
// alveola_audit_writer, чтение — alveola_audit_reader, ключи организаций —
// platform.tenant_keys; названия организаций — мок порта tenant.
func newEnv(t *testing.T, names map[uuid.UUID]string) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(pool))
	require.NoError(t, err)
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error) {
			name, ok := names[req.TenantID]
			if !ok {
				return tenantport.GetTenantResponse{}, apperr.Wrap(apperr.NotFound, assert.AnError)
			}
			return tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{TenantID: req.TenantID, Name: name}}, nil
		}).Maybe()
	clk := clock.NewFake(time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC))
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return &env{db: db, clock: clk, admin: admin, svc: app.New(app.Deps{
		Repo: repo.NewAuditRepo(pool), Reader: repo.NewAuditReader(pool), Keys: keys, Tenants: tenants,
		Clock: clk, Logger: slog.New(slog.DiscardHandler),
	})}
}

var op = port.Actor{Type: port.ActorPlatformOperator, ID: "operator-42"}

// US-706 (модуль): чтение данных организации сотрудником — запись с
// субъектом, объектом и временем; название организации в базе — только
// шифротекстом её ключа, в выдаче журнала — расшифрованным; после
// уничтожения ключа организации (удаление данных, FR-47a) запись остаётся,
// а название — нет.
func TestService_US706_ViewRecordedEncrypted(t *testing.T) {
	t.Parallel()
	org := uuid.New()
	e := newEnv(t, map[uuid.UUID]string{org: "Школа № 42 имени Петрова"})
	rec, err := e.svc.RecordAdminAction(t.Context(), port.RecordAdminActionRequest{
		TenantID: org, Actor: op, Action: port.ActionClientDataViewed, TargetType: "organization",
		TargetID: org.String(), ReasonCode: port.ReasonSupportRequest, Outcome: port.OutcomeSucceeded,
	})
	require.NoError(t, err)

	var (
		tenantID          uuid.UUID
		actor, action     string
		nameCT            []byte
		occurred          time.Time
		phase, outcome    string
		reason, targetTyp string
	)
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT tenant_id, actor_id, action, tenant_name_ciphertext, occurred_at, phase, outcome, reason_code, target_type
		FROM audit.audit_log WHERE audit_id = $1`, rec.AuditID).
		Scan(&tenantID, &actor, &action, &nameCT, &occurred, &phase, &outcome, &reason, &targetTyp))
	assert.Equal(t, org, tenantID)
	assert.Equal(t, "operator-42", actor)
	assert.Equal(t, "CLIENT_DATA_VIEWED", action)
	assert.Equal(t, "SUPPORT_REQUEST", reason)
	assert.Equal(t, "organization", targetTyp)
	assert.Equal(t, "SINGLE", phase)
	assert.Equal(t, "SUCCEEDED", outcome)
	assert.True(t, occurred.Equal(e.clock.Now()))
	assert.NotContains(t, string(nameCT), "Петров", "название — шифротекстом")

	log, err := e.svc.QueryAdminLog(t.Context(), port.QueryAdminLogRequest{TenantID: org})
	require.NoError(t, err)
	require.Len(t, log.Entries, 1)
	assert.Equal(t, "Школа № 42 имени Петрова", log.Entries[0].TenantName)
	assert.Equal(t, op, log.Entries[0].Actor)

	_, err = e.admin.Exec(t.Context(), `DELETE FROM platform.tenant_keys WHERE tenant_id = $1`, org)
	require.NoError(t, err)
	log, err = e.svc.QueryAdminLog(t.Context(), port.QueryAdminLogRequest{TenantID: org})
	require.NoError(t, err)
	require.Len(t, log.Entries, 1, "запись журнала переживает уничтожение ключа")
	assert.Empty(t, log.Entries[0].TenantName, "название больше не читается")
}

// Двухфазная запись в настоящей базе: завершение — вторая строка, строка
// начала не меняется (UPDATE запрещён правами и триггером, 10j/08);
// завершение читает начало ролью чтения; повтор — та же запись;
// неизвестная операция — NotFound.
func TestService_BeginCompleteTwoRows(t *testing.T) {
	t.Parallel()
	org := uuid.New()
	e := newEnv(t, map[uuid.UUID]string{org: "Офис"})
	begin, err := e.svc.BeginAdminAction(t.Context(), port.BeginAdminActionRequest{
		TenantID: org, Actor: op, Action: port.ActionTenantBlocked, TargetType: "organization", TargetID: org.String(),
		ReasonCode: port.ReasonTermsViolation, BeforeState: json.RawMessage(`{"status":"ACTIVE"}`),
		ReasonDetail: "массовая рассылка",
	})
	require.NoError(t, err)
	var beforeRow string
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT row_to_json(a)::text FROM audit.audit_log a
		WHERE correlation_id = $1`, begin.CorrelationID).Scan(&beforeRow))
	e.clock.Advance(2 * time.Second)
	done, err := e.svc.CompleteAdminAction(t.Context(), port.CompleteAdminActionRequest{
		CorrelationID: begin.CorrelationID, Outcome: port.OutcomeSucceeded, AfterState: json.RawMessage(`{"status":"BLOCKED_ADMIN"}`),
	})
	require.NoError(t, err)
	again, err := e.svc.CompleteAdminAction(t.Context(), port.CompleteAdminActionRequest{
		CorrelationID: begin.CorrelationID, Outcome: port.OutcomeSucceeded})
	require.NoError(t, err)
	assert.Equal(t, done.AuditID, again.AuditID)

	var n int
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT count(*) FROM audit.audit_log WHERE correlation_id = $1`,
		begin.CorrelationID).Scan(&n))
	assert.Equal(t, 2, n)
	var afterRow string
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT row_to_json(a)::text FROM audit.audit_log a
		WHERE correlation_id = $1 AND phase = 'BEGIN'`, begin.CorrelationID).Scan(&afterRow))
	assert.JSONEq(t, beforeRow, afterRow, "запись начала не изменена")
	assert.NotContains(t, afterRow, "рассылка")

	log, err := e.svc.QueryAdminLog(t.Context(), port.QueryAdminLogRequest{TenantID: org})
	require.NoError(t, err)
	require.Len(t, log.Entries, 2)
	assert.Equal(t, port.PhaseComplete, log.Entries[0].Phase, "новые первыми")
	assert.Equal(t, port.OutcomeSucceeded, log.Entries[0].Outcome)
	assert.Equal(t, port.PhaseBegin, log.Entries[1].Phase)
	assert.Empty(t, log.Entries[1].Outcome)

	_, err = e.svc.CompleteAdminAction(t.Context(), port.CompleteAdminActionRequest{CorrelationID: uuid.New(),
		Outcome: port.OutcomeFailed})
	assert.True(t, apperr.Is(err, apperr.NotFound))
}

// Отбор журнала: организация, сотрудник, период, страницы; записи уровня
// платформы — без организации; закрытые перечни — действие, код
// основания и субъект-сотрудник (запись автоматики в журнал операторов —
// отказ).
func TestService_QueryFiltersAndValidation(t *testing.T) {
	t.Parallel()
	a, b := uuid.New(), uuid.New()
	e := newEnv(t, map[uuid.UUID]string{a: "A", b: "B"})
	record := func(tenant uuid.UUID, actor string) {
		t.Helper()
		_, err := e.svc.RecordAdminAction(t.Context(), port.RecordAdminActionRequest{
			TenantID: tenant, Actor: port.Actor{Type: port.ActorPlatformOperator, ID: actor},
			Action: port.ActionClientDataViewed, TargetType: "organization", TargetID: "x",
			ReasonCode: port.ReasonSupportRequest, Outcome: port.OutcomeSucceeded,
		})
		require.NoError(t, err)
		e.clock.Advance(time.Minute)
	}
	start := e.clock.Now()
	record(a, "op-1")
	record(b, "op-2")
	record(a, "op-2")
	_, err := e.svc.RecordAdminAction(t.Context(), port.RecordAdminActionRequest{
		Actor: port.Actor{Type: port.ActorPlatformOperator, ID: "op-3"}, Action: port.ActionTenantBlocked,
		TargetType: "organization", TargetID: a.String(), ReasonCode: port.ReasonMFARequired, Outcome: port.OutcomeFailed,
	})
	require.NoError(t, err)

	byOrg, err := e.svc.QueryAdminLog(t.Context(), port.QueryAdminLogRequest{TenantID: a})
	require.NoError(t, err)
	assert.Len(t, byOrg.Entries, 2)
	byActor, err := e.svc.QueryAdminLog(t.Context(), port.QueryAdminLogRequest{ActorID: "op-2"})
	require.NoError(t, err)
	assert.Len(t, byActor.Entries, 2)
	window, err := e.svc.QueryAdminLog(t.Context(), port.QueryAdminLogRequest{
		Range: port.TimeRange{From: start.Add(time.Minute), To: start.Add(2 * time.Minute)}})
	require.NoError(t, err)
	require.Len(t, window.Entries, 1)
	assert.Equal(t, b, window.Entries[0].TenantID)
	all, err := e.svc.QueryAdminLog(t.Context(), port.QueryAdminLogRequest{Page: port.PageRequest{Limit: 3}})
	require.NoError(t, err)
	require.Len(t, all.Entries, 3)
	assert.Equal(t, uuid.Nil, all.Entries[0].TenantID, "отклонённая попытка — запись уровня платформы")
	assert.Equal(t, port.OutcomeFailed, all.Entries[0].Outcome)
	rest, err := e.svc.QueryAdminLog(t.Context(), port.QueryAdminLogRequest{Page: port.PageRequest{Limit: 3, Cursor: all.Page.NextCursor}})
	require.NoError(t, err)
	require.Len(t, rest.Entries, 1)
	assert.Empty(t, rest.Page.NextCursor)

	for name, req := range map[string]port.RecordAdminActionRequest{
		"автоматика": {TenantID: a, Actor: port.Actor{Type: port.ActorSystem, ID: "billing"}, Action: port.ActionTenantBlocked,
			TargetType: "organization", TargetID: "x", ReasonCode: port.ReasonTermsViolation, Outcome: port.OutcomeSucceeded},
		"неизвестное действие": {TenantID: a, Actor: op, Action: "TENANT_DELETED", TargetType: "organization", TargetID: "x",
			ReasonCode: port.ReasonSupportRequest, Outcome: port.OutcomeSucceeded},
		"свободный текст вместо кода": {TenantID: a, Actor: op, Action: port.ActionClientDataViewed, TargetType: "organization",
			TargetID: "x", ReasonCode: "клиент Иванов попросил", Outcome: port.OutcomeSucceeded},
		"уточнение у записи платформы": {Actor: op, Action: port.ActionClientDataViewed, TargetType: "platform", TargetID: "*",
			ReasonCode: port.ReasonSupportRequest, Outcome: port.OutcomeSucceeded, ReasonDetail: "Иванов"},
	} {
		_, err := e.svc.RecordAdminAction(t.Context(), req)
		assert.True(t, apperr.Is(err, apperr.Invalid), "%s: %v", name, err)
	}
	_, err = e.svc.QueryAdminLog(t.Context(), port.QueryAdminLogRequest{Page: port.PageRequest{Cursor: "чужой"}})
	assert.True(t, apperr.Is(err, apperr.BadRequest))
}
