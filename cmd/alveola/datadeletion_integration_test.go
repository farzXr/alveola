//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// startAppWithErasure — приложение для удаления данных организации
// (R1.5.3): бакет архивов выгрузки, административный API настоящего
// Keycloak (учётные записи участников удаляются шагом identity), тишина
// приёма показаний — секунда. Токены клиентского API выпускает testkit
// OIDC: идентификатор учётной записи Keycloak — sub токена.
func startAppWithErasure(t *testing.T) (addrs, testkit.KeycloakServer, string) {
	t.Helper()
	a, kc := setEnvErasure(t)
	stop := serveApp(t, a)
	t.Cleanup(stop)
	return a, kc, "http://" + a.public
}

// setEnvErasure — окружение startAppWithErasure без запуска приложения.
func setEnvErasure(t *testing.T) (addrs, testkit.KeycloakServer) {
	t.Helper()
	a := setEnv(t)
	kc := testkit.Keycloak(t)
	t.Setenv("ALVEOLA_KEYCLOAK_ADMIN__BASE_URL", kc.BaseURL)
	t.Setenv("ALVEOLA_KEYCLOAK_ADMIN__CLIENT_SECRET", kc.AdminClientSecret)
	s := testkit.ObjectStore(t)
	t.Setenv("ALVEOLA_OBJECTSTORE__ENDPOINT", s.Endpoint)
	t.Setenv("ALVEOLA_OBJECTSTORE__ACCESS_KEY", s.AccessKey)
	t.Setenv("ALVEOLA_OBJECTSTORE__SECRET_KEY", s.SecretKey)
	t.Setenv("ALVEOLA_OBJECTSTORE__TLS", "false")
	t.Setenv("ALVEOLA_DATALIFECYCLE__BUCKET", s.Bucket)
	t.Setenv("ALVEOLA_DATALIFECYCLE__QUIET_PERIOD", "1s")
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	return a, kc
}

// serveApp запускает процесс serve и возвращает его остановку (SIGTERM):
// учение восстановления останавливает приложение на время копии базы.
func serveApp(t *testing.T, a addrs) (stop func()) {
	t.Helper()
	done := startRun(t, a)
	return func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	}
}

// deletionJSON — заявка на удаление с шагами саги.
type deletionJSON struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
	DueAt  string `json:"dueAt"`
	Steps  []struct {
		Owner  string `json:"owner"`
		Status string `json:"status"`
	} `json:"steps"`
}

// US-205 (удаление), FR-47, FR-2a: «Given я Owner, When я подаю запрос на
// удаление, Then запрос получает срок исполнения не позднее 30 дней и
// отображает статус до завершения». Без повышенной аутентификации заявка
// отклоняется вызовом 401 с WWW-Authenticate (RFC 9470), с неверной
// фразой — 422; с MFA и названием организации — 202, организация —
// PENDING_DELETION. Сага исполняет все шаги: устройство отвязано,
// показания и агрегаты ClickHouse удалены, архив выгрузки удалён (ссылка —
// 404), учётная запись Keycloak удалена; в PostgreSQL у организации не
// остаётся ни одной строки, кроме заявки и журнала аудита: ключи
// шифрования уничтожены (R1.5.4). Заявка — COMPLETED, автор обезличен.
func TestServe_US205_DataDeletion(t *testing.T) {
	a, kc, base := startAppWithErasure(t)
	kcID := kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{
		Email: "erase-" + uuid.NewString()[:8] + "@example.test", EmailVerified: true,
	})
	owner := uuid.MustParse(kcID)
	orgID, token := createOrgWithToken(t, a, base, owner)
	tenant := uuid.MustParse(orgID)
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	// Тариф Pro: у пробного — две дорогие операции в сутки, а тест подаёт
	// выгрузку и четыре попытки удаления. Кэш контекста организации Gateway
	// ещё пуст — запросов с путём организации не было.
	_, err = conn.Exec(t.Context(), `UPDATE tenants.tenants SET plan = 'PRO' WHERE tenant_id = $1`, tenant)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		attrs, _ := kc.Admin().User(t, testkit.KeycloakClientRealm, kcID)["attributes"].(map[string]any) //nolint:errcheck // нет атрибутов — ждём
		v, _ := attrs["tenant_id"].([]any)                                                               //nolint:errcheck // нет атрибута — ждём
		return len(v) == 1 && v[0] == orgID
	}, 30*time.Second, 300*time.Millisecond, "учётная запись привязана к организации")
	org := base + "/api/v1/organizations/" + orgID

	// Данные организации: объект, привязанное устройство, показания,
	// готовый архив выгрузки.
	status, body := bearer(t, http.MethodPost, org+"/sites", token, `{"name":"Корпус"}`)
	require.Equal(t, http.StatusCreated, status, body)
	codes := importBatch(t, "US205D-"+uuid.NewString()[:8])
	serial, deviceID, code := codes[0][0], codes[0][1], codes[0][2]
	status, body = bearer(t, http.MethodPost, org+"/devices", token, fmt.Sprintf(`{"serialNumber":%q,"claimCode":%q}`, serial, code))
	require.Equal(t, http.StatusCreated, status, body)
	ch, err := clickhouse.Open(&clickhouse.Options{
		Addr: []string{os.Getenv("ALVEOLA_CH__ADDR")},
		Auth: clickhouse.Auth{Database: os.Getenv("ALVEOLA_CH__DATABASE"),
			Username: os.Getenv("ALVEOLA_CH__USER"), Password: os.Getenv("ALVEOLA_CH__PASSWORD")},
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, ch.Close()) }()
	require.NoError(t, ch.Exec(t.Context(), `
		INSERT INTO readings (tenant_id, device_id, observed_at, co2_ppm, temperature_c, humidity_pct, aqi,
		                      aqi_dominant_metric, aqi_formula_version, retention_days)
		VALUES (toUUID(?), toUUID(?), now64(3), 900, 22, 45, 60, 'CO2_PPM', 1, 30)`, orgID, deviceID))
	chCount := func(table string) uint64 {
		var n uint64
		require.NoError(t, ch.QueryRow(t.Context(), `SELECT count() FROM `+table+` WHERE tenant_id = toUUID(?)`, orgID).Scan(&n))
		return n
	}
	require.Equal(t, uint64(1), chCount("readings"))
	require.Positive(t, chCount("readings_hourly"), "агрегат собран представлением")

	requests := org + "/data-requests"
	status, body = bearer(t, http.MethodPost, requests, token, `{"kind":"export"}`)
	require.Equal(t, http.StatusAccepted, status, body)
	var export dataRequestJSON
	require.NoError(t, json.Unmarshal([]byte(body), &export))
	require.Eventually(t, func() bool {
		status, body := bearer(t, http.MethodGet, requests+"/"+export.ID, token, "")
		require.Equal(t, http.StatusOK, status, body)
		require.NoError(t, json.Unmarshal([]byte(body), &export))
		return export.Status == "ready"
	}, 60*time.Second, 200*time.Millisecond, "выгрузка не стала готовой")
	require.NotNil(t, export.ExportURI)
	link := *export.ExportURI
	assert.Equal(t, http.StatusOK, linkStatus(t, link))

	// FR-2a: без второго фактора — вызов повышенной аутентификации.
	deletion := `{"kind":"deletion","confirmationPhrase":"гимназия № 1"}`
	challenge, header := rawPost(t, requests, token, deletion)
	assert.Equal(t, http.StatusUnauthorized, challenge)
	assert.Contains(t, header.Get("WWW-Authenticate"), `error="insufficient_user_authentication"`)
	mfa := a.idp.MFAToken(t, owner, tenant)
	status, body = bearer(t, http.MethodPost, requests, mfa, `{"kind":"deletion","confirmationPhrase":"Другая школа"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, body)
	assert.Contains(t, body, "/confirmationPhrase")

	status, body = bearer(t, http.MethodPost, requests, mfa, deletion)
	require.Equal(t, http.StatusAccepted, status, body)
	var created deletionJSON
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	assert.Equal(t, "deletion", created.Kind)

	var (
		reqStatus string
		requester *uuid.UUID
		steps     []byte
	)
	load := func() {
		require.NoError(t, conn.QueryRow(t.Context(), `
			SELECT status, requested_by_user_id, steps FROM tenants.data_requests WHERE request_id = $1`, created.ID).
			Scan(&reqStatus, &requester, &steps))
	}
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		if load(); reqStatus == "COMPLETED" || reqStatus == "FAILED" {
			break
		}
	}
	require.Equal(t, "COMPLETED", reqStatus, "шаги: %s", steps)
	assert.Nil(t, requester, "автор заявки обезличен")
	var saved []struct {
		Owner  string `json:"owner"`
		Status string `json:"status"`
	}
	require.NoError(t, json.Unmarshal(steps, &saved))
	want := map[string]string{"devices": "DONE", "device_commands": "DONE", "telemetry": "DONE", "monitoring": "DONE",
		"notifications": "DONE", "sites": "DONE", "authz": "SKIPPED", "organization": "DONE", "identity": "DONE",
		"exports": "DONE", "outbox": "DONE", "tenant_keys": "DONE"}
	got := map[string]string{}
	for _, s := range saved {
		got[s.Owner] = s.Status
	}
	assert.Equal(t, want, got, "все шаги саги подтверждены")

	// Полнота: ни одной строки организации в PostgreSQL, кроме сохраняемых.
	rows, err := conn.Query(t.Context(), `
		SELECT table_schema || '.' || table_name FROM information_schema.columns
		WHERE column_name = 'tenant_id' AND table_schema NOT IN ('pg_catalog', 'information_schema')
		  AND (table_schema, table_name) IN (SELECT table_schema, table_name FROM information_schema.tables WHERE table_type = 'BASE TABLE')`)
	require.NoError(t, err)
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	require.NotEmpty(t, tables)
	kept := map[string]bool{"tenants.data_requests": true, "audit.audit_log": true}
	for _, table := range tables {
		if kept[table] {
			continue
		}
		var n int
		require.NoError(t, conn.QueryRow(t.Context(), `SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, tenant).Scan(&n))
		assert.Zero(t, n, "строки организации в %s", table)
	}
	var deviceStatus string
	var deviceTenant *uuid.UUID
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT status, tenant_id FROM devices.devices WHERE device_id = $1`, deviceID).
		Scan(&deviceStatus, &deviceTenant))
	assert.Equal(t, "UNBOUND", deviceStatus, "устройство отвязано и возвращено в пул")
	assert.Nil(t, deviceTenant)

	for _, table := range []string{"readings", "readings_hourly", "readings_daily"} {
		assert.Zero(t, chCount(table), "показания организации в %s", table)
	}
	assert.Equal(t, http.StatusNotFound, linkStatus(t, link), "архив выгрузки удалён")
	kc.Admin().RequireUserDeleted(t, testkit.KeycloakClientRealm, kcID)

	// Организации больше нет: её путь клиентскому API недоступен.
	status, body = bearer(t, http.MethodGet, requests, mfa, "")
	assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, status, body)
}

// rawPost — POST клиентского API: код и заголовки ответа (вызов
// повышенной аутентификации).
func rawPost(t *testing.T, rawURL, token, body string) (int, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, rawURL, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode, resp.Header
}

// linkStatus — код ответа хранилища по подписанной ссылке.
func linkStatus(t *testing.T, link string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, link, http.NoBody)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode
}

// 13-runbook.md, 4.34: заявка на удаление с отказом шага (FAILED)
// возобновляется подкомандой data retry — IN_PROGRESS, шаг с отказом
// снова ожидает, выполненный остаётся выполненным, задание саги — в
// очереди планировщика. Заявку на выгрузку и исполненную заявку
// подкоманда не трогает.
func TestData_RetryResumesFailedDeletion(t *testing.T) {
	a := setEnv(t)
	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"tenant", "create", "--name", "Школа"}, &out))
	tenantID := field(t, out.String(), "tenant_id")
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	insert := func(kind, status, steps string) string {
		id := uuid.Must(uuid.NewV7()).String()
		_, err := conn.Exec(t.Context(), `
			INSERT INTO tenants.data_requests (request_id, tenant_id, kind, status, failure_reason, steps, requested_at,
			                                   due_at, completed_at, updated_at)
			VALUES ($1, $2, $3, $4, CASE WHEN $4 = 'FAILED' THEN 'шаг monitoring: база недоступна' END, $5::jsonb,
			        now(), now() + interval '30 days', CASE WHEN $4 IN ('FAILED', 'COMPLETED') THEN now() END, now())`,
			id, tenantID, kind, status, steps)
		require.NoError(t, err)
		return id
	}
	failed := insert("DELETION", "FAILED", `[
		{"owner":"devices","status":"DONE","attempts":1,"completed_at":"2026-10-01T00:00:00Z","failure_reason":""},
		{"owner":"monitoring","status":"FAILED","attempts":25,"completed_at":null,"failure_reason":"база недоступна"}]`)

	out.Reset()
	require.NoError(t, run(ctx, []string{"data", "retry", "--tenant", tenantID, "--request", failed}, &out))
	assert.Equal(t, "IN_PROGRESS", field(t, out.String(), "status"))
	var (
		status string
		reason *string
		steps  []byte
		jobs   int
	)
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT status, failure_reason, steps FROM tenants.data_requests WHERE request_id = $1`, failed).
		Scan(&status, &reason, &steps))
	assert.Equal(t, "IN_PROGRESS", status)
	assert.Nil(t, reason)
	assert.Contains(t, string(steps), `"owner": "devices", "status": "DONE"`)
	assert.Contains(t, string(steps), `"owner": "monitoring", "status": "PENDING"`)
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT count(*) FROM scheduler.river_job WHERE kind = 'scheduler.data_deletion' AND args->>'request_id' = $1`, failed).
		Scan(&jobs))
	assert.Equal(t, 1, jobs, "задание саги поставлено")

	export := insert("EXPORT", "FAILED", `[]`)
	err = run(ctx, []string{"data", "retry", "--tenant", tenantID, "--request", export}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "только заявка на удаление")
	_, err = conn.Exec(t.Context(), `UPDATE tenants.data_requests SET status = 'COMPLETED' WHERE request_id = $1`, failed)
	require.NoError(t, err)
	err = run(ctx, []string{"data", "retry", "--tenant", tenantID, "--request", failed}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "уже исполнена")
}
