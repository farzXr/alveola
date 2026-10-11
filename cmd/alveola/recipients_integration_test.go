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

// siteOnlyMember — участник без роли уровня организации с ролью role на
// площадке site; возвращает его идентификатор.
func siteOnlyMember(t *testing.T, a addrs, base, org, orgID, ownerToken, site, role string) uuid.UUID {
	t.Helper()
	user, _ := joinWithToken(t, a, base, orgID, ownerToken, "viewer")
	status, body := bearer(t, http.MethodPatch, org+"/members/"+user.String(), ownerToken, `{"role":"none"}`)
	require.Equal(t, http.StatusOK, status, body)
	status, body = bearer(t, http.MethodPut, org+"/sites/"+site+"/members/"+user.String(), ownerToken, `{"role":"`+role+`"}`)
	require.Equal(t, http.StatusOK, status, body)
	return user
}

// US-605: «Given у меня роль только на площадке "Корпус А", When
// срабатывает тревога на устройстве корпуса Б, Then я не получаю
// сообщения ни по одному каналу и записи в журнале доставки для меня не
// создаётся» (FR-58). Сквозь процесс serve: тревога устройства корпуса Б
// — письма владельцу (роль организации) и дежурному корпуса Б; дежурный
// корпуса А не получает ничего, и записи журнала для него нет.
func TestServe_US605_RecipientsByScope(t *testing.T) {
	a, base := startApp(t)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	owner := uuid.New()
	orgID, ownerToken := createOrgWithToken(t, a, base, owner)
	org := base + "/api/v1/organizations/" + orgID
	allowSites(t, a, orgID, 2)
	siteA := createSiteAPI(t, org, ownerToken, "Корпус А")
	siteB := createSiteAPI(t, org, ownerToken, "Корпус Б")
	deviceB := placedDevice(t, orgID, org, ownerToken, "US605-B", siteB)
	operatorA := siteOnlyMember(t, a, base, org, orgID, ownerToken, siteA, "operator")
	operatorB := siteOnlyMember(t, a, base, org, orgID, ownerToken, siteB, "operator")
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне
	status, _, body := apiCall(t, http.MethodPost, org+"/rules", ownerToken,
		`{"scope":"device","deviceId":"`+deviceB+`","metric":"co2Ppm","operator":"gt","value":1000,
		  "forDurationSec":0,"severity":"critical"}`, "")
	require.Equal(t, http.StatusCreated, status, body)

	publish := deviceClient(t, deviceB)
	const subject = "[Alveola] Критическая тревога: CO₂ 1500 ppm — порог 1000 ppm"
	alertMails := func(user uuid.UUID) int {
		msgs, err := a.mail.Search(t.Context(), "to:"+user.String()+"@example.test")
		if err != nil {
			return 0
		}
		n := 0
		for _, m := range msgs {
			if m.Subject == subject {
				n++
			}
		}
		return n
	}
	// Показание повторяется, пока не придёт письмо владельцу: подписчик
	// MQTT подключается в фоне, и первое показание под нагрузкой стенда
	// может уйти до подписки. Повтор второй тревоги не даёт (ключ
	// подавления открытой тревоги).
	require.Eventually(t, func() bool {
		if alertMails(owner) > 0 {
			return true
		}
		require.Equal(t, byte(0), publish(`{"co2_ppm":1500,"temperature_c":22,"humidity_pct":45}`))
		return false
	}, 40*time.Second, 3*time.Second, "письмо о тревоге владельцу")
	// Ждётся письмо о тревоге, а не первое письмо: у дежурного в ящике
	// уже лежит приглашение.
	require.Eventually(t, func() bool { return alertMails(operatorB) > 0 }, 30*time.Second, 200*time.Millisecond,
		"письмо о тревоге дежурному корпуса Б")
	assert.Equal(t, 1, alertMails(owner))
	assert.Equal(t, 1, alertMails(operatorB))

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	var users []uuid.UUID
	require.Eventually(t, func() bool {
		rows, err := conn.Query(t.Context(), `
			SELECT user_id FROM notifications.notification_deliveries
			WHERE tenant_id = $1 AND alert_id IS NOT NULL AND site_id = $2`, orgID, siteB)
		if err != nil {
			return false
		}
		users, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err == nil && len(users) == 2
	}, 20*time.Second, 200*time.Millisecond, "журнал доставки: владелец и дежурный корпуса Б")
	assert.ElementsMatch(t, []uuid.UUID{owner, operatorB}, users)
	assert.NotContains(t, users, operatorA, "записи журнала для дежурного корпуса А нет")
	for _, m := range a.mail.WaitFor(t, operatorA.String()+"@example.test", 1, 5*time.Second) {
		assert.NotEqual(t, subject, m.Subject, "дежурный корпуса А письма о тревоге корпуса Б не получает")
	}
}
