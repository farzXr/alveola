//go:build integration

package main

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// US-601: «Given сработала тревога, When событие обработано
// Notifications, Then письмо отправлено не позднее целевой задержки
// (Каталог SLO)». Сквозь процесс serve: в организации владелец и
// дежурный (принял приглашение); критическая тревога по правилу
// «CO₂ > 1000» — письмо каждому на адрес его учётной записи (FR-26,
// FR-28: адресаты — участники организации, а не адрес из конфигурации);
// в журнале доставки — по записи на участника с каналом EMAIL и маской
// адреса; сквозная задержка «приём показания → приём письма релеем»
// (NFR-PERF-2) — два наблюдения гистограммы, оба не больше 30 с.
func TestServe_US601_AlertEmailToMembers(t *testing.T) {
	a, base := startApp(t)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	operator, _ := joinWithToken(t, a, base, orgID, token, "operator")
	org := base + "/api/v1/organizations/" + orgID
	deviceID := registerDevice(t, orgID, "US601-1")
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне
	status, _, body := apiCall(t, http.MethodPost, org+"/rules", token,
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":1000,
		  "forDurationSec":0,"severity":"critical"}`, "")
	require.Equal(t, http.StatusCreated, status, body)

	publish := deviceClient(t, deviceID)
	require.Equal(t, byte(0), publish(`{"co2_ppm":1500,"temperature_c":22,"humidity_pct":45}`))

	// Ждётся именно письмо о тревоге: у дежурного в ящике уже лежит
	// письмо-приглашение, и ожидание «первого письма» возвращалось раньше,
	// чем приходило письмо о тревоге (R1.3.9: отбор адресатов стал
	// длиннее, и гонка проявилась).
	for _, user := range []uuid.UUID{owner, operator} {
		var alert []string
		require.Eventually(t, func() bool {
			msgs, err := a.mail.Search(t.Context(), "to:"+user.String()+"@example.test")
			if err != nil {
				return false
			}
			alert = alert[:0]
			for _, m := range msgs {
				if m.Subject == "[Alveola] Критическая тревога: CO₂ 1500 ppm — порог 1000 ppm" {
					alert = append(alert, m.ID)
				}
			}
			return len(alert) > 0
		}, 30*time.Second, 200*time.Millisecond, "письмо о тревоге участнику %s", user)
		assert.Len(t, alert, 1, "письмо о тревоге участнику %s", user)
	}

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	type row struct {
		user          uuid.UUID
		channel       string
		masked        string
		status        string
		withChannelID bool
	}
	var got []row
	require.Eventually(t, func() bool {
		rows, err := conn.Query(t.Context(), `
			SELECT user_id, channel, address_masked, status, channel_id IS NOT NULL
			FROM notifications.notification_deliveries
			WHERE tenant_id = $1 AND alert_id IS NOT NULL ORDER BY address_masked`, orgID)
		if err != nil {
			return false
		}
		got, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
			var x row
			return x, r.Scan(&x.user, &x.channel, &x.masked, &x.status, &x.withChannelID)
		})
		return err == nil && len(got) == 2 && got[0].status == "SENT" && got[1].status == "SENT"
	}, 20*time.Second, 200*time.Millisecond, "журнал доставки: по записи на участника")
	users := map[uuid.UUID]string{owner: owner.String()[:1] + "***@example.test",
		operator: operator.String()[:1] + "***@example.test"}
	for _, r := range got {
		assert.Equal(t, "EMAIL", r.channel)
		assert.True(t, r.withChannelID, "запись ссылается на контактный канал")
		assert.Equal(t, users[r.user], r.masked, "адресат — участник, адрес по маске")
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+a.ops+"/metrics", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	metrics, err := io.ReadAll(resp.Body)
	require.NoError(t, resp.Body.Close())
	require.NoError(t, err)
	assert.Contains(t, string(metrics), "# TYPE alveola_pipeline_notification_latency_seconds histogram")
	assert.Regexp(t, `(?m)^alveola_pipeline_notification_latency_seconds_count\{channel="email",[^}]*severity="critical"[^}]*\} 2$`,
		string(metrics))
	assert.Regexp(t, `(?m)^alveola_pipeline_notification_latency_seconds_bucket\{channel="email",[^}]*severity="critical",le="30"\} 2$`,
		string(metrics), "письма приняты релеем не позднее 30 с от приёма показания (NFR-PERF-2)")
}
