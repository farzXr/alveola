//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/api"
)

// US-703: «Given организация нарушает условия, When сотрудник блокирует
// её с указанием основания, Then доступ закрыт, кроме выгрузки данных;
// When поступает оплата, Then блокировка НЕ снимается — она снимается
// только решением сотрудника». Сквозь процесс serve: сотрудник с вторым
// фактором блокирует организацию на слушателе консоли — клиентский API
// организации отвечает 403 tenant-blocked (кроме выгрузки данных), копия
// статуса у устройств становится BLOCKED_ADMIN (приём показаний закрыт),
// в журнале аудита — начало и завершение операции; снятие блокировки
// сотрудником возвращает доступ, повторное снятие — 409. Правило
// «оплата блокировку не снимает» — доменный тест
// TestTenant_US703_PaymentDoesNotUnblock (оплаты до R3 нет).
func TestServe_US703_BlockUnblock(t *testing.T) {
	a, base := startApp(t)
	orgID, owner := createOrgWithToken(t, a, base, uuid.New())
	org := base + "/api/v1/organizations/" + orgID
	status, _, body := apiCall(t, http.MethodGet, org+"/devices", owner, "", "")
	require.Equal(t, http.StatusOK, status, body)
	var out bytes.Buffer
	require.NoError(t, run(t.Context(), []string{"device", "register", "--tenant", orgID, "--serial", "ALV-BLOCK-1"}, &out))
	deviceID := field(t, out.String(), "device_id")

	staff := a.idp.StaffToken(t, uuid.NewString())
	console := "http://" + a.support + "/api/v1/support/organizations/" + orgID
	status, body = bearer(t, http.MethodPost, console+"/block", staff, `{"reason":"массовая рассылка с устройств"}`)
	require.Equal(t, http.StatusOK, status, body)
	var o api.SupportOrganization
	require.NoError(t, json.Unmarshal([]byte(body), &o))
	assert.Equal(t, api.TenantStatusBlockedAdmin, o.Status)

	status, _, body = apiCall(t, http.MethodGet, org+"/devices", owner, "", "")
	assert.Equal(t, http.StatusForbidden, status, body)
	assert.Contains(t, body, "problems/tenant-blocked")
	// Выгрузка данных заблокированной доступна (FR-33, R1.5.2): заявка
	// принимается, её состояние читается.
	status, header, body := apiCall(t, http.MethodPost, org+"/data-requests", owner, `{"kind":"export"}`, "")
	require.Equal(t, http.StatusAccepted, status, body)
	status, _, body = apiCall(t, http.MethodGet, base+header.Get("Location"), owner, "", "")
	assert.Equal(t, http.StatusOK, status, body)
	status, _, body = apiCall(t, http.MethodGet, org+"/data-requests", owner, "", "")
	assert.Equal(t, http.StatusOK, status, body)

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	deviceStatus := func() string {
		var s string
		require.NoError(t, conn.QueryRow(t.Context(), `SELECT coalesce(tenant_status, '') FROM devices.devices WHERE device_id = $1`,
			deviceID).Scan(&s))
		return s
	}
	require.Eventually(t, func() bool { return deviceStatus() == "BLOCKED_ADMIN" }, 30*time.Second, 200*time.Millisecond,
		"копия статуса у устройств — по событию tenant.status.changed")

	var phases []string
	rows, err := conn.Query(t.Context(), `SELECT phase || ':' || coalesce(outcome, '') FROM audit.audit_log
		WHERE tenant_id = $1 AND action = 'TENANT_BLOCKED' ORDER BY occurred_at, phase DESC`, orgID)
	require.NoError(t, err)
	phases, err = pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Equal(t, []string{"BEGIN:", "COMPLETE:SUCCEEDED"}, phases)

	status, body = bearer(t, http.MethodPost, console+"/unblock", staff, `{"reason":"нарушение устранено клиентом"}`)
	require.Equal(t, http.StatusOK, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &o))
	assert.Equal(t, api.TenantStatusTrial, o.Status, "статус до блокировки")
	status, _, body = apiCall(t, http.MethodGet, org+"/devices", owner, "", "")
	assert.Equal(t, http.StatusOK, status, body)
	require.Eventually(t, func() bool { return deviceStatus() == "TRIAL" }, 30*time.Second, 200*time.Millisecond)

	status, body = bearer(t, http.MethodPost, console+"/unblock", staff, `{"reason":"повторное снятие блокировки"}`)
	assert.Equal(t, http.StatusConflict, status, body)
}
