//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bootstrapAndBind — устройство партии получает операционный сертификат
// первичным выпуском и привязывается к организации кодом. Возвращает
// устройство, серийный номер и заводской сертификат.
func bootstrapAndBind(t *testing.T, deviceAddr, devices, token, batch string) (uuid.UUID, string) {
	t.Helper()
	codes := importBatch(t, batch)
	serial, deviceID, code := codes[0][0], uuid.MustParse(codes[0][1]), codes[0][2]
	factory := factoryTLS(t, deviceID, serial)
	_, csr := deviceKey(t, deviceID)
	status, body, err := devicePost(t, deviceAddr, "/devices/bootstrap", &factory, bootstrapBody(csr))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, body)
	status, body = bearer(t, http.MethodPost, devices, token, fmt.Sprintf(`{"serialNumber":%q,"claimCode":%q}`, serial, code))
	require.Equal(t, http.StatusCreated, status, body)
	return deviceID, serial
}

// openOfflineAlert заводит открытую тревогу о потере связи устройства —
// как её создал бы Monitoring & Rules по HEARTBEAT_TIMEOUT (порог
// признака живости — 85 с, ждать его в тесте незачем).
func openOfflineAlert(t *testing.T, conn *pgx.Conn, tenant, device uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := conn.Exec(t.Context(), `
		INSERT INTO rules.alerts (alert_id, tenant_id, device_id, kind, state, dedup_key, severity, seq, repeat_index,
		                          triggered_at, offline_reason)
		VALUES ($1, $2, $3, 'DEVICE_OFFLINE', 'FIRING', $4, 'WARNING', nextval('rules.alert_event_seq'), 0, now(),
		        'HEARTBEAT_TIMEOUT')`, id, tenant, device, tenant.String()+":"+device.String()+"::DEVICE_OFFLINE")
	require.NoError(t, err)
	return id
}

// US-507, FR-22e (R1.6.2): «Given открыта тревога о потере связи, When
// устройство возвращается в сеть либо отвязывается, Then тревога
// закрывается с указанием основания» — и при отзыве сертификата.
//
// Сквозь процесс serve, step-ca и EMQX теста: устройство получает
// сертификат первичным выпуском и привязывается; у него открыта тревога о
// потере связи. Владелец отзывает сертификат с причиной lost: 200 с
// отозванным сертификатом; в реестре — REVOKED/LOST; Device Runtime
// публикует OFFLINE с причиной CERTIFICATE_REVOKED, Monitoring & Rules
// закрывает тревогу основанием DEVICE_UNBOUND; устройство остаётся в
// организации. Повтор — 200 с пустым перечнем. Второе устройство отозвано
// как скомпрометированное: оно заблокировано и покидает организацию
// (карточка — 404), повторный первичный выпуск — 403 (устройство
// BLOCKED).
func TestServe_US507_RevokeCertificateClosesAlerts(t *testing.T) {
	a, deviceAddr := startAppWithDevices(t)
	base := "http://" + a.public
	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	tenant := uuid.MustParse(orgID)
	devices := base + "/api/v1/organizations/" + orgID + "/devices"
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()

	deviceID, _ := bootstrapAndBind(t, deviceAddr, devices, token, "R162-L-"+uuid.NewString()[:8])
	alertID := openOfflineAlert(t, conn, tenant, deviceID)
	revoke := devices + "/" + deviceID.String() + "/certificate/revoke"
	status, body := bearer(t, http.MethodPost, revoke, token, `{"reason":"lost"}`)
	require.Equal(t, http.StatusOK, status, body)
	var res struct {
		DeviceID       string    `json:"deviceId"`
		RevokedSerials []string  `json:"revokedSerials"`
		EffectiveAt    time.Time `json:"effectiveAt"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &res))
	assert.Equal(t, deviceID.String(), res.DeviceID)
	require.Len(t, res.RevokedSerials, 1)
	assert.WithinDuration(t, time.Now(), res.EffectiveAt, 10*time.Second, "запрет действует сразу (NFR-SEC-5)")
	var certStatus, reason string
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT status, coalesce(revocation_reason, '') FROM devices.device_certificates WHERE device_id = $1`, deviceID).
		Scan(&certStatus, &reason))
	assert.Equal(t, "REVOKED", certStatus)
	assert.Equal(t, "LOST", reason)

	require.Eventually(t, func() bool {
		var state, resolution string
		err := conn.QueryRow(t.Context(), `SELECT state, coalesce(resolution, '') FROM rules.alerts WHERE alert_id = $1`,
			alertID).Scan(&state, &resolution)
		return err == nil && state == "RESOLVED" && resolution == "DEVICE_UNBOUND"
	}, 30*time.Second, 200*time.Millisecond, "тревога о потере связи закрыта отзывом сертификата")
	var runtimeReason string
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT payload->>'reason' FROM runtime.outbox
		WHERE topic = 'device.status.changed.v1' AND payload->>'device_id' = $1 ORDER BY seq DESC LIMIT 1`,
		deviceID.String()).Scan(&runtimeReason))
	assert.Equal(t, "CERTIFICATE_REVOKED", runtimeReason)
	status, body = bearer(t, http.MethodGet, devices+"/"+deviceID.String(), token, "")
	require.Equal(t, http.StatusOK, status, "утерянное устройство остаётся в организации: %s", body)

	status, body = bearer(t, http.MethodPost, revoke, token, `{"reason":"lost"}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"revokedSerials":[]`, "повтор — отзывать уже нечего")

	compromised, serial := bootstrapAndBind(t, deviceAddr, devices, token, "R162-C-"+uuid.NewString()[:8])
	status, body = bearer(t, http.MethodPost, devices+"/"+compromised.String()+"/certificate/revoke", token,
		`{"reason":"compromised"}`)
	require.Equal(t, http.StatusOK, status, body)
	require.Eventually(t, func() bool {
		var st string
		return conn.QueryRow(t.Context(), `SELECT status FROM devices.devices WHERE device_id = $1`, compromised).
			Scan(&st) == nil && st == "BLOCKED"
	}, 30*time.Second, 200*time.Millisecond, "скомпрометированное устройство заблокировано")
	status, _ = bearer(t, http.MethodGet, devices+"/"+compromised.String(), token, "")
	assert.Equal(t, http.StatusNotFound, status, "заблокированное устройство покинуло организацию")
	factory := factoryTLS(t, compromised, serial)
	_, csr := deviceKey(t, compromised)
	status, body, err = devicePost(t, deviceAddr, "/devices/bootstrap", &factory, bootstrapBody(csr))
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, status, "заблокированное устройство первичный выпуск не проходит: %s", body)
}
