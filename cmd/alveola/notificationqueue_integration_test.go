//go:build integration

package main

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Результат R2.4.1 сквозь процесс serve: с rabbitmq.url оповещение о
// критической тревоге доставляется через RabbitMQ (решение Р-12) — письмо
// приходит, в очереди river схемы notifications только задание публикации
// (notification_publish, завершено), заданий доставки river нет; рабочие
// очереди брокера после доставки пусты; публикация и потребление идут по
// разным соединениям (R2.4.2).
func TestServe_R241_AlertEmailThroughRabbitMQ(t *testing.T) {
	a := setEnv(t)
	v := testkit.RabbitMQ(t).Vhost(t)
	t.Setenv("ALVEOLA_RABBITMQ__URL", v.URL)
	t.Setenv("ALVEOLA_RABBITMQ__USERNAME", v.AdminUser)
	t.Setenv("ALVEOLA_RABBITMQ__PASSWORD", v.AdminPassword)
	t.Setenv("ALVEOLA_RABBITMQ__DECLARE_TOPOLOGY", "true")
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	done := startRun(t, a)
	t.Cleanup(func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(30 * time.Second):
			t.Error("приложение не остановилось")
		}
	})
	base := "http://" + a.public

	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	org := base + "/api/v1/organizations/" + orgID
	status, _, body := apiCall(t, http.MethodGet, org+"/devices", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	deviceID := registerDevice(t, orgID, "R241-1")
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне
	status, _, body = apiCall(t, http.MethodPost, org+"/rules", token,
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":1000,
		  "forDurationSec":0,"severity":"critical"}`, "")
	require.Equal(t, http.StatusCreated, status, body)
	publish := deviceClient(t, deviceID)
	require.Equal(t, byte(0), publish(`{"co2_ppm":1500,"temperature_c":22,"humidity_pct":45}`))

	require.Eventually(t, func() bool {
		msgs, err := a.mail.Search(t.Context(), "to:"+owner.String()+"@example.test")
		if err != nil {
			return false
		}
		for _, m := range msgs {
			if m.Subject == "[Alveola] Критическая тревога: CO₂ 1500 ppm — порог 1000 ppm" {
				return true
			}
		}
		return false
	}, 30*time.Second, 200*time.Millisecond, "письмо о тревоге через RabbitMQ")

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	kinds := map[string]string{}
	require.Eventually(t, func() bool {
		rows, err := conn.Query(t.Context(), `SELECT kind, state::text FROM notifications.river_job
			WHERE args ->> 'tenant_id' = $1`, orgID)
		require.NoError(t, err)
		defer rows.Close()
		clear(kinds)
		for rows.Next() {
			var kind, state string
			require.NoError(t, rows.Scan(&kind, &state))
			kinds[kind] = state
		}
		return kinds["notification_publish"] == "completed"
	}, 10*time.Second, 100*time.Millisecond)
	assert.Equal(t, map[string]string{"notification_publish": "completed"}, kinds, "заданий доставки river нет")
	for _, q := range []string{"notifications.critical", "notifications.default", "notifications.dlq"} {
		require.Eventually(t, func() bool {
			n, err := v.QueueDepth(t.Context(), q)
			return err == nil && n == 0
		}, 15*time.Second, 500*time.Millisecond, q)
	}

	// Публикация и потребление — на разных соединениях (R2.4.2): брокер
	// блокирует публикующее соединение целиком, а подтверждения потребителей
	// должны проходить и тогда.
	var names []string
	require.Eventually(t, func() bool {
		var err error
		names, err = v.ConnectionNames(t.Context())
		if err != nil {
			return false
		}
		has := func(suffix string) bool {
			return slices.ContainsFunc(names, func(n string) bool { return strings.HasSuffix(n, suffix) })
		}
		return has("-publish") && has("-consume")
	}, 15*time.Second, 500*time.Millisecond, "соединения публикации и потребления раздельны: %v", &names)
}
