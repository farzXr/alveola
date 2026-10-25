//go:build integration

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// startAppWithExports — приложение с бакетом архивов выгрузки данных
// организации (datalifecycle.bucket, R1.5.2) в хранилище testkit.
func startAppWithExports(t *testing.T) (addrs, string) {
	t.Helper()
	a := setEnv(t)
	s := testkit.ObjectStore(t)
	t.Setenv("ALVEOLA_OBJECTSTORE__ENDPOINT", s.Endpoint)
	t.Setenv("ALVEOLA_OBJECTSTORE__ACCESS_KEY", s.AccessKey)
	t.Setenv("ALVEOLA_OBJECTSTORE__SECRET_KEY", s.SecretKey)
	t.Setenv("ALVEOLA_OBJECTSTORE__TLS", "false")
	t.Setenv("ALVEOLA_DATALIFECYCLE__BUCKET", s.Bucket)
	// Показания выгружаются из ClickHouse: таблицы — миграциями.
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	done := startRun(t, a)
	t.Cleanup(func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	})
	return a, "http://" + a.public
}

// dataRequestJSON — заявка в ответе клиентского API.
type dataRequestJSON struct {
	ID              string     `json:"id"`
	Kind            string     `json:"kind"`
	Status          string     `json:"status"`
	RequestedAt     time.Time  `json:"requestedAt"`
	DueAt           time.Time  `json:"dueAt"`
	ExportURI       *string    `json:"exportUri"`
	ExportExpiresAt *time.Time `json:"exportExpiresAt"`
	FailureReason   *string    `json:"failureReason"`
}

// US-205 (выгрузка): «Given я Owner, When я подаю запрос на выгрузку, Then
// запрос получает срок исполнения не позднее 30 дней и отображает статус
// до готовности архива». Заявка — 202 со сроком 30 дней; планировщик
// исполняет её по событию; состояние доходит до ready со ссылкой на архив
// и сроком его хранения; архив по ссылке — ZIP с оглавлением, организацией,
// участником-владельцем, журналом действий и показаниями (FR-46);
// повторная заявка во время исполнения не создаёт второй.
func TestServe_US205_DataExport(t *testing.T) {
	a, base := startAppWithExports(t)
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	requests := base + "/api/v1/organizations/" + orgID + "/data-requests"

	status, body := bearer(t, http.MethodPost, requests, token, `{"kind":"export"}`)
	require.Equal(t, http.StatusAccepted, status, body)
	var created dataRequestJSON
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	assert.Equal(t, "export", created.Kind)
	assert.Contains(t, []string{"pending", "inProgress", "ready"}, created.Status)
	assert.Equal(t, 30*24*time.Hour, created.DueAt.Sub(created.RequestedAt), "срок — не позднее 30 дней (NFR-COMPL-1)")

	var ready dataRequestJSON
	require.Eventually(t, func() bool {
		status, body := bearer(t, http.MethodGet, requests+"/"+created.ID, token, "")
		require.Equal(t, http.StatusOK, status, body)
		require.NoError(t, json.Unmarshal([]byte(body), &ready))
		require.NotEqual(t, "failed", ready.Status, body)
		return ready.Status == "ready"
	}, 60*time.Second, 200*time.Millisecond, "выгрузка не стала готовой")
	require.NotNil(t, ready.ExportURI, "ссылка на архив")
	require.NotNil(t, ready.ExportExpiresAt)
	assert.InDelta(t, float64(7*24*time.Hour), float64(time.Until(*ready.ExportExpiresAt)), float64(time.Hour),
		"архив хранится неделю (datalifecycle.export_ttl)")

	files := download(t, *ready.ExportURI)
	for _, name := range []string{"manifest.json", "organization.json", "members.json", "invitations.json", "sites.json",
		"site_roles.json", "devices.json", "rules.json", "alerts.json", "notification_log.json", "activity_log.json",
		"readings.csv"} {
		assert.Contains(t, files, name)
	}
	var manifest struct {
		Format    string `json:"format"`
		RequestID string `json:"request_id"`
		Omitted   []struct {
			What string `json:"what"`
		} `json:"omitted"`
	}
	require.NoError(t, json.Unmarshal(files["manifest.json"], &manifest))
	assert.Equal(t, "alveola-export/1", manifest.Format)
	assert.Equal(t, created.ID, manifest.RequestID)
	// Журнал действий организации (R2.7.1) — в архиве, а не в перечне
	// невыгруженного.
	assert.Empty(t, manifest.Omitted)
	assert.True(t, json.Valid(files["activity_log.json"]), "журнал действий — JSON")
	assert.Contains(t, string(files["organization.json"]), "Гимназия № 1")
	assert.Contains(t, string(files["members.json"]), owner.String()+"@example.test", "адрес владельца")
	assert.Contains(t, string(files["readings.csv"]), "device_id,site_id,observed_at")

	// Заявка не исполняется — повтор возвращает её же; готовая — новая
	// заявка создаётся заново.
	status, body = bearer(t, http.MethodPost, requests, token, `{"kind":"export"}`)
	require.Equal(t, http.StatusAccepted, status, body)
	var second dataRequestJSON
	require.NoError(t, json.Unmarshal([]byte(body), &second))
	assert.NotEqual(t, created.ID, second.ID)
	status, body = bearer(t, http.MethodGet, requests, token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, created.ID)
	assert.Contains(t, body, second.ID)
}

// download — архив по подписанной ссылке: имя файла → содержимое.
func download(t *testing.T, link string) map[string][]byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, link, http.NoBody)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	require.NoError(t, err)
	out := map[string][]byte{}
	for _, f := range zr.File {
		r, err := f.Open()
		require.NoError(t, err)
		content, err := io.ReadAll(r)
		require.NoError(t, err)
		require.NoError(t, r.Close())
		out[f.Name] = content
	}
	return out
}

// FR-33, FR-46: заблокированная администратором организация выгружает
// данные — заявка и её состояние доступны, прочие операции — 403
// tenant-blocked; приостановленная (отменившая подписку) — тоже подаёт
// заявку, хотя изменения ей недоступны.
func TestServe_DataExportWhenBlocked(t *testing.T) {
	a, base := startAppWithExports(t)
	for _, status := range []string{"BLOCKED_ADMIN", "PENDING_DELETION"} {
		owner := uuid.New()
		orgID, token := createOrgWithToken(t, a, base, owner)
		setTenantStatus(t, a, orgID, status)
		requests := base + "/api/v1/organizations/" + orgID + "/data-requests"

		code, body := bearer(t, http.MethodPost, requests, token, `{"kind":"export"}`)
		require.Equal(t, http.StatusAccepted, code, "%s: %s", status, body)
		code, body = bearer(t, http.MethodGet, requests, token, "")
		require.Equal(t, http.StatusOK, code, "%s: %s", status, body)
		code, body = bearer(t, http.MethodPost, base+"/api/v1/organizations/"+orgID+"/sites", token, `{"name":"Корпус"}`)
		assert.Equal(t, http.StatusForbidden, code, "%s: %s", status, body)
	}
}

// setTenantStatus — состояние организации в обход API (отмена подписки —
// R3; блокировку через консоль поддержки проверяет
// TestServe_US703_BlockUnblock). Кэш состояния Gateway ещё пуст:
// организация создана, но запросов с её путём не было.
func setTenantStatus(t *testing.T, a addrs, orgID, status string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	// Сроки и состояние до блокировки — по ограничениям таблицы: у пробного
	// тарифа вне ожидания подтверждения — окончание пробного периода, у
	// ожидания удаления — дата удаления, у заблокированной администратором —
	// статус до блокировки (tenants_blocked_from_check, R1.4.3).
	_, err = conn.Exec(t.Context(), `
		UPDATE tenants.tenants
		SET status = $2::text, trial_ends_at = coalesce(trial_ends_at, now() + interval '14 days'),
		    deletion_scheduled_at = CASE WHEN $2::text = 'PENDING_DELETION' THEN now() + interval '30 days' END,
		    blocked_from_status = CASE WHEN $2::text = 'BLOCKED_ADMIN' THEN 'TRIAL' END,
		    status_reason = CASE WHEN $2::text = 'BLOCKED_ADMIN' THEN 'нарушение условий' END
		WHERE tenant_id = $1`, orgID, status)
	require.NoError(t, err)
}
