//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/api"
)

// US-704: «Given клиент называет серийный номер, When сотрудник выполняет
// поиск, Then видны состояние устройства, состояние сертификата и
// последние отказы обработки; код привязки не отображается». Сквозь
// процесс serve: устройство организации, отказ обработки его показания в
// очереди неразобранных; сотрудник находит устройство по номеру на
// слушателе консоли — состояние, организация, отказ по классу; кода
// привязки в ответе нет; показ записан в журнал аудита. Сертификат —
// модульный тест (точка входа устройств в этом стенде выключена).
func TestServe_US704_FindDeviceBySerial(t *testing.T) {
	a, _ := startApp(t)
	var out bytes.Buffer
	require.NoError(t, run(t.Context(), []string{"tenant", "create", "--name", "Школа с датчиком"}, &out))
	tenantID := field(t, out.String(), "tenant_id")
	out.Reset()
	require.NoError(t, run(t.Context(), []string{"device", "register", "--tenant", tenantID, "--serial", "ALV-704-1"}, &out))
	deviceID := field(t, out.String(), "device_id")

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	_, err = conn.Exec(t.Context(), `
		INSERT INTO platform.failed_messages (id, tenant_id, original_topic, original_partition, original_offset,
		    original_key, original_payload, original_headers, failure_class, failure_message, replayable,
		    consumer_group, failed_at)
		VALUES ($1, NULL, 'telemetry.raw.v1', 0, 1, $2::text::bytea, '\x01', '{}', 'SCHEMA_INVALID', 'поле co2_ppm',
		        false, 'telemetry.ingestion', now())`, uuid.New(), deviceID)
	require.NoError(t, err)

	status, _, body := getWith(t, "http://"+a.support+"/api/v1/support/devices?serialNumber=ALV-704-1",
		a.idp.StaffToken(t, uuid.NewString()))
	require.Equal(t, http.StatusOK, status, body)
	var v api.SupportDeviceView
	require.NoError(t, json.Unmarshal([]byte(body), &v))
	assert.Equal(t, deviceID, v.DeviceId.String())
	assert.Equal(t, api.SupportDeviceViewStatusBound, v.Status)
	assert.Equal(t, tenantID, v.OrganizationId.String())
	assert.Equal(t, "Школа с датчиком", *v.OrganizationName)
	require.NotNil(t, v.RecentFailures)
	require.Len(t, *v.RecentFailures, 1)
	assert.Equal(t, "SCHEMA_INVALID", *(*v.RecentFailures)[0].FailureClass)
	assert.Nil(t, v.Certificate, "сертификат не выпускался")
	assert.NotContains(t, body, "claimCode")
	assert.NotContains(t, body, "поле co2_ppm", "текст отказа не показывается")

	var n int
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT count(*) FROM audit.audit_log
		WHERE tenant_id = $1 AND action = 'CLIENT_DATA_VIEWED' AND target_type = 'device' AND target_id = $2`,
		tenantID, deviceID).Scan(&n))
	assert.Equal(t, 1, n, "показ устройства записан в журнал аудита")

	status, _, _ = getWith(t, "http://"+a.support+"/api/v1/support/devices?serialNumber=ALV-NOPE", a.idp.StaffToken(t, uuid.NewString()))
	assert.Equal(t, http.StatusNotFound, status)
}
