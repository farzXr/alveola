//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/adapter/crl"
	"alveola/internal/platform/testkit"
)

// US-702: «Given устройство привязано к организации A, When выполняется
// ForceRebind с указанием причины, Then устройство привязано к
// организации B, а действие зафиксировано в audit-журнале». FR-34 —
// сверка ожидаемой текущей организации, FR-17a — отзыв сертификата
// прежней привязки, FR-35 — журнал.
//
// Сквозь процесс serve, step-ca и EMQX теста: устройство партии получает
// операционный сертификат, привязывается к A по коду и подключается.
// Сотрудник с неверной ожидаемой организацией получает 404 (устройство не
// тронуто, попытка — в журнале с исходом FAILED); с верной — 200, новый
// код привязки. Затем: устройство
// принадлежит B (A — 404), сессия разорвана и повторное подключение тем
// же сертификатом отклонено, сертификат отозван с причиной REBOUND,
// прежней организации опубликовано OFFLINE с причиной DEVICE_UNBOUND (её
// тревоги по устройству закрываются), в журнале аудита — начало и
// завершение операции в организации A. Устройство проходит первичный
// выпуск заново (после перепривязки он разрешён), но подключиться может
// только после истечения запрета идентификатора клиента (здесь 90 с; в
// кластере — 5 минут), и публикует уже в B.
func TestServe_US702_ForceRebind(t *testing.T) {
	t.Setenv("ALVEOLA_PROVISIONING__REVOCATION_BAN_TTL", "90s")
	a, deviceAddr := startAppWithDevices(t)
	base := "http://" + a.public
	broker := testkit.EMQX(t)
	p := testkit.PKI(t)
	ops, err := url.Parse("http://" + a.ops + crl.Path)
	require.NoError(t, err)
	p.ServeCRL(t, &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.Out.URL = ops
		r.Out.Host = ops.Host
	}})

	codes := importBatch(t, "R145-"+uuid.NewString()[:8])
	serial, deviceID, code := codes[0][0], uuid.MustParse(codes[0][1]), codes[0][2]
	factory := factoryTLS(t, deviceID, serial)
	key, csr := deviceKey(t, deviceID)
	status, body, err := devicePost(t, deviceAddr, "/devices/bootstrap", &factory, bootstrapBody(csr))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, body)
	var boot struct {
		OperationalCertificate string `json:"operationalCertificate"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &boot))
	cert := operationalTLS(t, boot.OperationalCertificate, key)

	orgA, ownerA := createOrgWithToken(t, a, base, uuid.New())
	orgB, ownerB := createOrgWithToken(t, a, base, uuid.New())
	devicesA := base + "/api/v1/organizations/" + orgA + "/devices"
	status, body = bearer(t, http.MethodPost, devicesA, ownerA, fmt.Sprintf(`{"serialNumber":%q,"claimCode":%q}`, serial, code))
	require.Equal(t, http.StatusCreated, status, body)
	status, body = bearer(t, http.MethodGet, base+"/api/v1/organizations/"+orgB+"/devices", ownerB, "")
	require.Equal(t, http.StatusOK, status, body, "организация B в пробном периоде принимает устройства")

	lost := make(chan struct{})
	var c *paho.Client
	require.Eventually(t, func() bool {
		var rc byte
		c, rc, err = mqttConnect(t, broker, cert, lost)
		return err == nil && rc == 0
	}, 30*time.Second, time.Second, "привязанное к A устройство подключается")
	defer func() { _ = c.Disconnect(&paho.Disconnect{}) }() //nolint:errcheck // сессия уже разорвана брокером

	staff := a.idp.StaffToken(t, uuid.NewString())
	rebind := "http://" + a.support + "/api/v1/support/devices/" + deviceID.String() + "/force-rebind"
	orgC, _ := createOrgWithToken(t, a, base, uuid.New())
	status, body = bearer(t, http.MethodPost, rebind, staff,
		fmt.Sprintf(`{"expectedOrgId":%q,"newOrgId":%q,"reason":"смена юрлица клиента, договор 17"}`, orgC, orgB))
	require.Equal(t, http.StatusNotFound, status, "ожидаемая организация не совпадает с текущей: %s", body)

	status, body = bearer(t, http.MethodPost, rebind, staff,
		fmt.Sprintf(`{"expectedOrgId":%q,"newOrgId":%q,"reason":"смена юрлица клиента, договор 17"}`, orgA, orgB))
	require.Equal(t, http.StatusOK, status, body)
	rebound := time.Now()
	var res struct {
		Device             map[string]any `json:"device"`
		ClaimCode          string         `json:"claimCode"`
		CertificateRevoked bool           `json:"certificateRevoked"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &res))
	assert.Regexp(t, `^[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{5}$`, res.ClaimCode)
	assert.True(t, res.CertificateRevoked)
	assert.Equal(t, "bound", res.Device["status"])
	assert.Nil(t, res.Device["siteId"])

	status, body = bearer(t, http.MethodGet, base+"/api/v1/organizations/"+orgB+"/devices/"+deviceID.String(), ownerB, "")
	assert.Equal(t, http.StatusOK, status, "устройство — в организации B: %s", body)
	status, _ = bearer(t, http.MethodGet, devicesA+"/"+deviceID.String(), ownerA, "")
	assert.Equal(t, http.StatusNotFound, status, "прежней организации устройство больше не принадлежит")

	select {
	case <-lost:
		t.Logf("сессия разорвана через %s после перепривязки", time.Since(rebound).Round(time.Millisecond))
	case <-time.After(60 * time.Second):
		t.Fatal("сессия прежней привязки не разорвана за 60 с")
	}
	require.Eventually(t, func() bool { ok, _ := refused(t, broker, cert); return ok }, 60*time.Second, 500*time.Millisecond,
		"повторное подключение прежним сертификатом отклонено")

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	var certStatus, reason string
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT status, coalesce(revocation_reason, '') FROM devices.device_certificates WHERE device_id = $1`, deviceID).
		Scan(&certStatus, &reason))
	assert.Equal(t, "REVOKED", certStatus)
	assert.Equal(t, "REBOUND", reason, "отзыв с причиной перепривязки (FR-17a)")
	require.Eventually(t, func() bool {
		var n int
		require.NoError(t, conn.QueryRow(t.Context(), `SELECT count(*) FROM runtime.outbox
			WHERE tenant_id = $1 AND payload->>'device_id' = $2 AND payload->>'reason' = 'DEVICE_UNBOUND'`,
			orgA, deviceID.String()).Scan(&n))
		return n == 1
	}, 30*time.Second, 200*time.Millisecond, "прежней организации — OFFLINE/DEVICE_UNBOUND: её тревоги закрываются")
	rows, err := conn.Query(t.Context(), `SELECT phase || ':' || coalesce(outcome, '') FROM audit.audit_log
		WHERE tenant_id = $1 AND action = 'DEVICE_FORCE_REBOUND' AND target_id = $2 AND reason_code = 'OWNERSHIP_TRANSFER'
		ORDER BY occurred_at, phase DESC`, orgA, deviceID.String())
	require.NoError(t, err)
	phases, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Equal(t, []string{"BEGIN:", "COMPLETE:SUCCEEDED"}, phases, "перепривязка — в журнале организации A")
	var failed int
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT count(*) FROM audit.audit_log
		WHERE tenant_id = $1 AND action = 'DEVICE_FORCE_REBOUND' AND phase = 'COMPLETE' AND outcome = 'FAILED'`, orgC).Scan(&failed))
	assert.Equal(t, 1, failed, "отклонённая попытка (неверная ожидаемая организация) — в журнале с исходом FAILED")

	// Первичный выпуск заново — разрешён после перепривязки; подключиться
	// новым сертификатом устройство может только после запрета.
	key2, csr2 := deviceKey(t, deviceID)
	status, body, err = devicePost(t, deviceAddr, "/devices/bootstrap", &factory, bootstrapBody(csr2))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, "первичный выпуск после перепривязки: %s", body)
	require.NoError(t, json.Unmarshal([]byte(body), &boot))
	cert2 := operationalTLS(t, boot.OperationalCertificate, key2)
	if time.Since(rebound) < 60*time.Second {
		ok, why := refused(t, broker, cert2)
		assert.True(t, ok, "во время запрета идентификатора клиента не подключается и новый сертификат")
		t.Logf("во время запрета: %s", why)
	}
	time.Sleep(time.Until(rebound.Add(100 * time.Second)))
	var c2 *paho.Client
	require.Eventually(t, func() bool {
		var rc byte
		c2, rc, err = mqttConnect(t, broker, cert2, nil)
		return err == nil && rc == 0
	}, 60*time.Second, time.Second, "после запрета устройство подключается новым сертификатом")
	pub, err := c2.Publish(t.Context(), &paho.Publish{Topic: "devices/" + deviceID.String() + "/heartbeat", QoS: 1, Payload: []byte(`{}`)})
	require.NoError(t, err)
	assert.Contains(t, []byte{0x00, 0x10}, pub.ReasonCode, "публикация принята — устройство работает в организации B")
	_ = c2.Disconnect(&paho.Disconnect{}) //nolint:errcheck // конец теста
}
