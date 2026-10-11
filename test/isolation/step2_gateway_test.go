//go:build isolation

package isolation

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Шаг 2 (10-test-strategy.md, раздел 5): пользователь tenant-A пытается
// прочитать, изменить и удалить правило tenant-B (R0.7.1) и создать
// правило на устройстве tenant-B. Шаг 3–4: каждая попытка — 404, тело
// совпадает с ответом для заведомо несуществующего идентификатора, и
// строки tenant-B не изменились. Собственное правило tenant-A
// читается — проверка не вырождена в «всё отвечает 404».
func TestStep2_ForeignRulesAreIndistinguishable(t *testing.T) {
	t.Parallel()
	g := newStack(t, rolesReal)
	orgA := "/api/v1/organizations/" + g.tenants.A.ID.String()
	foreign, missing := g.tenants.B.RuleIDs[0].String(), uuid.NewString()

	status, body := g.call(t, http.MethodGet, orgA+"/rules/"+g.tenants.A.RuleIDs[0].String(), "")
	require.Equal(t, http.StatusOK, status, "своё правило: %s", body)

	for _, op := range []struct{ method, body string }{
		{http.MethodGet, ""},
		{http.MethodPatch, `{"value":5000}`},
		{http.MethodDelete, ""},
	} {
		fs, fbody := g.call(t, op.method, orgA+"/rules/"+foreign, op.body)
		ms, mbody := g.call(t, op.method, orgA+"/rules/"+missing, op.body)
		require.Equal(t, http.StatusNotFound, fs, "%s чужого правила: %s", op.method, fbody)
		require.Equal(t, http.StatusNotFound, ms, "%s несуществующего правила: %s", op.method, mbody)
		assert.Equal(t, problemFields(t, mbody), problemFields(t, fbody), "%s: чужое неотличимо от несуществующего", op.method)
	}

	createOn := func(device string) (int, []byte) {
		return g.call(t, http.MethodPost, orgA+"/rules",
			`{"scope":"device","deviceId":"`+device+`","metric":"co2Ppm","operator":"gt","value":1000}`)
	}
	fs, fbody := createOn(g.tenants.B.DeviceIDs[0].String())
	ms, mbody := createOn(uuid.NewString())
	require.Equal(t, http.StatusNotFound, fs, string(fbody))
	require.Equal(t, http.StatusNotFound, ms, string(mbody))
	assert.Equal(t, problemFields(t, mbody), problemFields(t, fbody), "правило на устройстве tenant-B")

	var value float64
	var deleted bool
	require.NoError(t, g.admin.QueryRow(t.Context(),
		`SELECT value, deleted_at IS NOT NULL FROM rules.rules WHERE rule_id = $1`, g.tenants.B.RuleIDs[0]).Scan(&value, &deleted))
	assert.InDelta(t, 1000, value, 0, "правило tenant-B не изменено")
	assert.False(t, deleted, "правило tenant-B не удалено")
	var n int
	require.NoError(t, g.admin.QueryRow(t.Context(),
		`SELECT count(*) FROM rules.rules WHERE device_id = $1`, g.tenants.B.DeviceIDs[0]).Scan(&n))
	assert.Equal(t, 1, n, "на устройстве tenant-B правило не создано")
}

// Шаг 2 для тревог (R0.7.2, R0.7.5): тревога tenant-B не читается и не
// подтверждается пользователем tenant-A (404, как несуществующая) и не
// попадает в его журнал; своя тревога читается и в журнале есть.
func TestStep2_ForeignAlertsAreIndistinguishable(t *testing.T) {
	t.Parallel()
	g := newStack(t, rolesReal)
	orgA := "/api/v1/organizations/" + g.tenants.A.ID.String()

	status, body := g.call(t, http.MethodGet, orgA+"/alerts/"+g.tenants.A.AlertIDs[0].String(), "")
	require.Equal(t, http.StatusOK, status, "своя тревога: %s", body)

	fs, fbody := g.call(t, http.MethodGet, orgA+"/alerts/"+g.tenants.B.AlertIDs[0].String(), "")
	ms, mbody := g.call(t, http.MethodGet, orgA+"/alerts/"+uuid.NewString(), "")
	require.Equal(t, http.StatusNotFound, fs, string(fbody))
	require.Equal(t, http.StatusNotFound, ms, string(mbody))
	assert.Equal(t, problemFields(t, mbody), problemFields(t, fbody), "чужая тревога неотличима от несуществующей")

	// «Подтвердить его тревогу» (R0.7.5): тот же 404, тревога tenant-B
	// остаётся неподтверждённой.
	fs, fbody = g.call(t, http.MethodPost, orgA+"/alerts/"+g.tenants.B.AlertIDs[0].String()+"/ack", "")
	ms, mbody = g.call(t, http.MethodPost, orgA+"/alerts/"+uuid.NewString()+"/ack", "")
	require.Equal(t, http.StatusNotFound, fs, string(fbody))
	require.Equal(t, http.StatusNotFound, ms, string(mbody))
	assert.Equal(t, problemFields(t, mbody), problemFields(t, fbody), "подтверждение чужой тревоги")
	var state string
	require.NoError(t, g.admin.QueryRow(t.Context(),
		`SELECT state FROM rules.alerts WHERE alert_id = $1`, g.tenants.B.AlertIDs[0]).Scan(&state))
	assert.Equal(t, "FIRING", state, "тревога tenant-B не подтверждена")

	status, body = g.call(t, http.MethodGet, orgA+"/alerts", "")
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), g.tenants.A.AlertIDs[0].String())
	assert.NotContains(t, string(body), g.tenants.B.AlertIDs[0].String(), "журнал — только своей организации")
}

// Шаг 2 для контактных каналов (R0.8.1): канал пользователя tenant-B не
// подтверждается и не удаляется пользователем tenant-A (404, тело как у
// несуществующего), не попадает в его перечень и не меняется; свой
// канал — адрес учётной записи из фикстуры — в перечне есть.
func TestStep2_ForeignContactChannelsAreIndistinguishable(t *testing.T) {
	t.Parallel()
	g := newStack(t, rolesReal)
	orgA := "/api/v1/organizations/" + g.tenants.A.ID.String() + "/notifications/channels"
	foreign, missing := g.tenants.B.ChannelIDs[0].String(), uuid.NewString()

	status, body := g.call(t, http.MethodGet, orgA, "")
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), g.tenants.A.ChannelIDs[0].String(), "свой канал")
	assert.NotContains(t, string(body), foreign, "перечень — только свои каналы")

	for _, op := range []struct{ method, suffix, body string }{
		{http.MethodPost, "/verify", `{"code":"123456"}`},
		{http.MethodDelete, "", ""},
	} {
		fs, fbody := g.call(t, op.method, orgA+"/"+foreign+op.suffix, op.body)
		ms, mbody := g.call(t, op.method, orgA+"/"+missing+op.suffix, op.body)
		require.Equal(t, http.StatusNotFound, fs, "%s чужого канала: %s", op.method, fbody)
		require.Equal(t, http.StatusNotFound, ms, "%s несуществующего канала: %s", op.method, mbody)
		assert.Equal(t, problemFields(t, mbody), problemFields(t, fbody), "%s: чужое неотличимо от несуществующего", op.method)
	}
	var st string
	require.NoError(t, g.admin.QueryRow(t.Context(),
		`SELECT verification_status FROM notifications.contact_channels WHERE channel_id = $1`, g.tenants.B.ChannelIDs[0]).Scan(&st))
	assert.Equal(t, "VERIFIED", st, "канал tenant-B не тронут")
}

// Шаг 2 для журнала доставки (R0.8.5): в журнале организации A нет
// записей организации B — ни перечнем, ни отбором по тревоге B (пустой
// журнал, как у несуществующей тревоги); своя запись — есть.
func TestStep2_ForeignDeliveriesAreInvisible(t *testing.T) {
	t.Parallel()
	g := newStack(t, rolesReal)
	log := "/api/v1/organizations/" + g.tenants.A.ID.String() + "/notifications/log"

	status, body := g.call(t, http.MethodGet, log, "")
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), g.tenants.A.DeliveryIDs[0].String(), "своя запись")
	assert.NotContains(t, string(body), g.tenants.B.DeliveryIDs[0].String(), "журнал — только своей организации")

	fs, fbody := g.call(t, http.MethodGet, log+"?alertId="+g.tenants.B.AlertIDs[0].String(), "")
	ms, mbody := g.call(t, http.MethodGet, log+"?alertId="+uuid.NewString(), "")
	require.Equal(t, http.StatusOK, fs, string(fbody))
	require.Equal(t, http.StatusOK, ms, string(mbody))
	assert.JSONEq(t, `{"items":[]}`, string(fbody), "тревога B — пустой журнал")
	assert.JSONEq(t, string(mbody), string(fbody), "неотличимо от несуществующей тревоги")
}
