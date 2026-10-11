//go:build integration

package app_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/tenant/port"
)

// org — организация теста (служебное создание).
func (e *env) org(t *testing.T, name string) uuid.UUID {
	t.Helper()
	resp, err := e.svc.CreateTenant(t.Context(), port.CreateTenantRequest{Name: name})
	require.NoError(t, err)
	return resp.Tenant.TenantID
}

// US-205 (выгрузка), часть Tenant Management: заявка Owner получает срок
// 30 дней и состояние pending; событие tenant.data-request.created — в
// tenants.outbox той же транзакцией; повторный запрос, пока заявка
// исполняется, возвращает её же и события не пишет.
func TestDataRequests_RequestExport(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tenant, owner := e.org(t, "Школа"), uuid.New()

	first, err := e.svc.RequestDataExport(ctx, port.RequestDataExportRequest{TenantID: tenant, RequestedByUserID: owner})
	require.NoError(t, err)
	assert.True(t, first.Created)
	r := first.Request
	assert.Equal(t, port.DataRequestExport, r.Kind)
	assert.Equal(t, port.DataRequestPending, r.Status)
	assert.Equal(t, owner, r.RequestedByUserID)
	assert.Equal(t, 30*24*time.Hour, r.DueAt.Sub(r.RequestedAt), "срок — 30 дней (NFR-COMPL-1)")

	again, err := e.svc.RequestDataExport(ctx, port.RequestDataExportRequest{TenantID: tenant, RequestedByUserID: owner})
	require.NoError(t, err)
	assert.False(t, again.Created)
	assert.Equal(t, r.RequestID, again.Request.RequestID)

	conn, err := pgx.Connect(ctx, e.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(ctx)) }()
	rows, err := conn.Query(ctx, `SELECT payload FROM tenants.outbox WHERE tenant_id = $1 AND topic = $2`, tenant,
		port.TopicDataRequestCreated)
	require.NoError(t, err)
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	require.Len(t, payloads, 1, "одно событие на заявку")
	var ev port.DataRequestCreated
	require.NoError(t, json.Unmarshal(payloads[0], &ev))
	assert.Equal(t, r.RequestID, ev.RequestID)
	assert.Equal(t, tenant, ev.TenantID)
	assert.Equal(t, port.DataRequestExport, ev.Kind)

	_, err = e.svc.RequestDataExport(ctx, port.RequestDataExportRequest{TenantID: tenant})
	assert.True(t, apperr.Is(err, apperr.Invalid), "без заявителя")
}

// Переходы исполнителя и чтение: готовая выгрузка — с адресом архива и
// сроком; недопустимый переход — Conflict; чужая заявка — NotFound
// (FR-51); после готовности новая заявка создаётся заново.
func TestDataRequests_StatusAndIsolation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tenant, other := e.org(t, "А"), e.org(t, "Б")
	got, err := e.svc.RequestDataExport(ctx, port.RequestDataExportRequest{TenantID: tenant, RequestedByUserID: uuid.New()})
	require.NoError(t, err)
	id := got.Request.RequestID

	update := func(u port.UpdateDataRequestStatusRequest) (port.DataRequestInfo, error) {
		u.TenantID, u.RequestID = tenant, id
		resp, err := e.svc.UpdateDataRequestStatus(ctx, u)
		return resp.Request, err
	}
	_, err = update(port.UpdateDataRequestStatusRequest{Status: port.DataRequestCompleted})
	assert.True(t, apperr.Is(err, apperr.Conflict), "PENDING → COMPLETED: %v", err)
	_, err = update(port.UpdateDataRequestStatusRequest{Status: port.DataRequestInProgress})
	require.NoError(t, err)
	expires := e.clock.Now().Add(7 * 24 * time.Hour)
	ready, err := update(port.UpdateDataRequestStatusRequest{Status: port.DataRequestReady,
		ExportURI: "s3://exports/k.zip", ExportExpiresAt: expires})
	require.NoError(t, err)
	assert.Equal(t, port.DataRequestReady, ready.Status)

	read, err := e.svc.GetDataRequest(ctx, port.GetDataRequestRequest{TenantID: tenant, RequestID: id})
	require.NoError(t, err)
	assert.Equal(t, "s3://exports/k.zip", read.Request.ExportURI)
	assert.True(t, expires.Equal(read.Request.ExportExpiresAt))
	assert.False(t, read.Request.CompletedAt.IsZero())

	_, err = e.svc.GetDataRequest(ctx, port.GetDataRequestRequest{TenantID: other, RequestID: id})
	assert.True(t, apperr.Is(err, apperr.NotFound), "чужая заявка")
	_, err = e.svc.UpdateDataRequestStatus(ctx, port.UpdateDataRequestStatusRequest{TenantID: other, RequestID: id,
		Status: port.DataRequestFailed})
	assert.True(t, apperr.Is(err, apperr.NotFound), "чужая заявка не меняется")

	next, err := e.svc.RequestDataExport(ctx, port.RequestDataExportRequest{TenantID: tenant, RequestedByUserID: uuid.New()})
	require.NoError(t, err)
	assert.True(t, next.Created, "готовая выгрузка не мешает новой")
	assert.NotEqual(t, id, next.Request.RequestID)
}

// Перечень организации — новые первыми, постранично; служебный перебор
// (пустая организация, И-6) — незавершённые заявки всех организаций без
// заявителя и адреса архива (колонки роли перебора).
func TestDataRequests_ListAndScan(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a, b := e.org(t, "А"), e.org(t, "Б")
	var ids []uuid.UUID
	for range 3 {
		got, err := e.svc.RequestDataExport(ctx, port.RequestDataExportRequest{TenantID: a, RequestedByUserID: uuid.New()})
		require.NoError(t, err)
		ids = append(ids, got.Request.RequestID)
		// Завершить, чтобы следующая заявка создавалась заново.
		for _, s := range []port.DataRequestStatus{port.DataRequestInProgress, port.DataRequestFailed} {
			_, err := e.svc.UpdateDataRequestStatus(ctx, port.UpdateDataRequestStatusRequest{TenantID: a,
				RequestID: got.Request.RequestID, Status: s, FailureReason: "проверка"})
			require.NoError(t, err)
		}
	}
	pending, err := e.svc.RequestDataExport(ctx, port.RequestDataExportRequest{TenantID: b, RequestedByUserID: uuid.New()})
	require.NoError(t, err)

	first, err := e.svc.ListDataRequests(ctx, port.ListDataRequestsRequest{TenantID: a, Page: port.PageRequest{Limit: 2}})
	require.NoError(t, err)
	require.Len(t, first.Requests, 2)
	assert.Equal(t, ids[2], first.Requests[0].RequestID, "новые первыми")
	assert.Equal(t, ids[1], first.Requests[1].RequestID)
	require.NotEmpty(t, first.Page.NextCursor)
	second, err := e.svc.ListDataRequests(ctx, port.ListDataRequestsRequest{TenantID: a,
		Page: port.PageRequest{Limit: 2, Cursor: first.Page.NextCursor}})
	require.NoError(t, err)
	require.Len(t, second.Requests, 1)
	assert.Equal(t, ids[0], second.Requests[0].RequestID)
	assert.Empty(t, second.Page.NextCursor)
	assert.Equal(t, "проверка", second.Requests[0].FailureReason)

	bad, err := e.svc.ListDataRequests(ctx, port.ListDataRequestsRequest{TenantID: a, Page: port.PageRequest{Cursor: "%%%"}})
	require.NoError(t, err)
	assert.Empty(t, bad.Requests, "неразбираемый курсор — пустая страница")

	scan, err := e.svc.ListDataRequests(ctx, port.ListDataRequestsRequest{})
	require.NoError(t, err)
	require.Len(t, scan.Requests, 1, "только незавершённые: прерванные заявки А не перебираются")
	assert.Equal(t, pending.Request.RequestID, scan.Requests[0].RequestID)
	assert.Equal(t, b, scan.Requests[0].TenantID)
	assert.Equal(t, uuid.Nil, scan.Requests[0].RequestedByUserID, "заявитель роли перебора не виден")
	assert.False(t, scan.Requests[0].DueAt.IsZero())
}

// R1.5.4: повтор удаления после восстановления копии, в которой
// организация была заблокирована сотрудником (R1.4.3), а удалили её позже,
// после снятия блокировки. Повтор переводит её в PENDING_DELETION и
// сбрасывает статус до блокировки и основание: ограничение
// tenants_blocked_from_check допускает их только у BLOCKED_ADMIN, и
// переход с сохранёнными колонками отвергался бы — журнал уничтожений не
// повторялся бы именно для такой организации.
func TestDataRequests_ReplayDeletionBlockedInBackup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	created, err := e.svc.CreateTenant(ctx, port.CreateTenantRequest{Name: "Нарушитель", Plan: port.PlanBasic})
	require.NoError(t, err)
	tenant := created.Tenant.TenantID
	_, err = e.svc.BlockTenant(ctx, port.BlockTenantRequest{TenantID: tenant, Reason: "массовая рассылка", SupportOperatorID: "op-1"})
	require.NoError(t, err)

	requestID := uuid.New()
	replayed, err := e.svc.ReplayDeletion(ctx, port.ReplayDeletionRequest{TenantID: tenant, RequestID: requestID,
		RequestedAt: time.Now().Add(-time.Hour)})
	require.NoError(t, err)
	assert.True(t, replayed.Created, "в копии заявки не было — создана заново")
	assert.Equal(t, requestID, replayed.Request.RequestID, "прежний идентификатор заявки")
	assert.Equal(t, port.DataRequestDeletion, replayed.Request.Kind)

	conn, err := pgx.Connect(ctx, e.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(ctx)) }()
	var (
		status        string
		blockedFrom   *string
		statusReason  *string
		scheduledAtOK bool
	)
	require.NoError(t, conn.QueryRow(ctx, `SELECT status, blocked_from_status, status_reason, deletion_scheduled_at IS NOT NULL
		FROM tenants.tenants WHERE tenant_id = $1`, tenant).Scan(&status, &blockedFrom, &statusReason, &scheduledAtOK))
	assert.Equal(t, "PENDING_DELETION", status)
	assert.Nil(t, blockedFrom, "статус до блокировки сброшен")
	assert.Nil(t, statusReason, "основание блокировки сброшено")
	assert.True(t, scheduledAtOK)
}
