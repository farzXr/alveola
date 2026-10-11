//go:build integration

package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// US-305: «Given известен серийный номер непривязанного устройства, When
// выполняется серия неверных попыток ввода кода, Then после пятой
// попытки привязка блокируется по времени, счётчик попыток сохраняется
// несмотря на отказ операции, а ответ не отличается от ответа для
// несуществующего устройства». Сквозь процесс serve: пять неверных кодов
// — 404, шестая попытка с верным кодом — тот же 404, тело как у
// несуществующего серийного номера, без Retry-After.
//
// Тот же общий механизм ограничения частоты — у восстановления доступа
// (R0.4.5): одиннадцатый запрос с одного адреса за 15 минут — 429
// rate-limited с Retry-After и X-RateLimit-*.
func TestServe_US305_BindingAttemptsAndResetLimit(t *testing.T) {
	a, base := startApp(t)
	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	devices := base + "/api/v1/organizations/" + orgID + "/devices"
	status, body := bearer(t, http.MethodGet, devices, token, "")
	require.Equal(t, http.StatusOK, status, body)

	codes := importBatch(t, "US305-1", "US305-2")
	serial, code, wrong := codes[0][0], codes[0][2], codes[1][2]
	bind := func(serial, code string) (int, string) {
		return bearer(t, http.MethodPost, devices, token, fmt.Sprintf(`{"serialNumber":%q,"claimCode":%q}`, serial, code))
	}
	for i := range 5 {
		s, b := bind(serial, wrong)
		require.Equal(t, http.StatusNotFound, s, "попытка %d: %s", i+1, b)
	}
	lockedStatus, locked := bind(serial, code)
	require.Equal(t, http.StatusNotFound, lockedStatus, "шестая попытка с верным кодом отклонена: %s", locked)
	_, none := bind("US305-NONE", code)
	assert.Equal(t, problemBody(t, none), problemBody(t, locked), "ответ блокировки неотличим от несуществующего устройства")

	var failed int
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT c.failed_attempts FROM devices.device_claims c JOIN devices.devices d USING (device_id)
		WHERE d.serial_number = $1`, serial).Scan(&failed))
	assert.GreaterOrEqual(t, failed, 5, "счётчик сохранён несмотря на отказы")

	reset := func(email string) (int, http.Header) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/api/v1/auth/password-reset",
			strings.NewReader(`{"email":"`+email+`"}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_, err = io.Copy(io.Discard, resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, resp.Header
	}
	for i := range 10 {
		st, _ := reset(fmt.Sprintf("u%d-%s@example.test", i, uuid.NewString()[:6]))
		require.Equal(t, http.StatusAccepted, st, i)
	}
	st, h := reset("one-more@example.test")
	assert.Equal(t, http.StatusTooManyRequests, st)
	assert.NotEmpty(t, h.Get("Retry-After"))
	assert.Equal(t, "10", h.Get("X-RateLimit-Limit"))
	assert.Equal(t, "0", h.Get("X-RateLimit-Remaining"))
}
