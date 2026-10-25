//go:build isolation

package isolation

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// probe — обращение пользователя tenant-A к ресурсу по прямому
// идентификатору в маршруте своей организации (10-test-strategy.md,
// раздел 5, шаг 2). Один и тот же запрос выполняется с идентификатором
// ресурса tenant-B (foreign) и с заведомо несуществующим (missing).
type probe struct {
	name    string
	method  string
	path    func(id string) string
	body    string
	foreign func(s *stack) uuid.UUID
}

// directProbes — все операции R0 над ресурсом организации по прямому
// идентификатору: устройства (карточка, отвязка, отзыв сертификата — R1.6.2, состояние связи, история
// телеметрии), правила, тревоги, их подтверждение и ручное закрытие (R1.6.1), участники,
// приглашения, контактные каналы, площадки и закрепление устройств за
// площадками (R1.3.5), заявки на выгрузку данных (R1.5.2). Создание правила на чужом устройстве и
// привязка чужого устройства по серийному номеру идентифицируют ресурс
// телом запроса и проверяются отдельно (TestStep2_ForeignRulesAreIndistinguishable,
// TestStep2_BindForeignDeviceBySerial).
func directProbes() []probe {
	history := func(id string) string {
		to := time.Now().UTC().Truncate(time.Second)
		q := url.Values{"from": {to.Add(-6 * time.Hour).Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)},
			"resolution": {"hour"}}
		return "/devices/" + id + "/telemetry/history?" + q.Encode()
	}
	device := func(s *stack) uuid.UUID { return s.tenants.B.DeviceIDs[0] }
	rule := func(s *stack) uuid.UUID { return s.tenants.B.RuleIDs[0] }
	alert := func(s *stack) uuid.UUID { return s.tenants.B.AlertIDs[0] }
	member := func(s *stack) uuid.UUID { return s.tenants.B.UserIDs[0] }
	invitation := func(s *stack) uuid.UUID { return s.tenants.B.InvitationIDs[0] }
	channel := func(s *stack) uuid.UUID { return s.tenants.B.ChannelIDs[0] }
	site := func(s *stack) uuid.UUID { return s.tenants.B.SiteIDs[0] }
	request := func(s *stack) uuid.UUID { return s.tenants.B.DataRequestIDs[0] }
	under := func(prefix, suffix string) func(string) string {
		return func(id string) string { return prefix + id + suffix }
	}
	return []probe{
		{"карточка устройства", http.MethodGet, under("/devices/", ""), "", device},
		{"отвязка устройства", http.MethodDelete, under("/devices/", ""), "", device},
		{"состояние связи устройства", http.MethodGet, under("/devices/", "/status"), "", device},
		{"история телеметрии", http.MethodGet, history, "", device},
		{"команды устройства", http.MethodGet, under("/devices/", "/commands"), "", device},
		{"отзыв сертификата устройства", http.MethodPost, under("/devices/", "/certificate/revoke"), `{"reason":"lost"}`, device},
		{"постановка команды устройству", http.MethodPost, under("/devices/", "/commands"),
			`{"kind":"setTelemetryInterval","telemetryIntervalSec":60}`, device},
		{"чтение правила", http.MethodGet, under("/rules/", ""), "", rule},
		{"изменение правила", http.MethodPatch, under("/rules/", ""), `{"value":5000}`, rule},
		{"удаление правила", http.MethodDelete, under("/rules/", ""), "", rule},
		{"карточка тревоги", http.MethodGet, under("/alerts/", ""), "", alert},
		{"подтверждение тревоги", http.MethodPost, under("/alerts/", "/ack"), "", alert},
		{"ручное закрытие тревоги", http.MethodPost, under("/alerts/", "/resolve"), `{"comment":"Чужая тревога"}`, alert},
		{"смена роли участника", http.MethodPatch, under("/members/", ""), `{"role":"viewer"}`, member},
		{"исключение участника", http.MethodDelete, under("/members/", ""), "", member},
		{"отзыв приглашения", http.MethodDelete, under("/invitations/", ""), "", invitation},
		{"подтверждение канала", http.MethodPost, under("/notifications/channels/", "/verify"), `{"code":"123456"}`, channel},
		{"удаление канала", http.MethodDelete, under("/notifications/channels/", ""), "", channel},
		{"карточка площадки", http.MethodGet, under("/sites/", ""), "", site},
		{"изменение площадки", http.MethodPatch, under("/sites/", ""), `{"name":"Чужая"}`, site},
		{"удаление площадки", http.MethodDelete, under("/sites/", ""), "", site},
		{"закрепление устройства за площадкой", http.MethodPut, under("/devices/", "/site"), `{"siteId":"` + uuid.NewString() + `"}`, device},
		{"открепление устройства от площадки", http.MethodDelete, under("/devices/", "/site"), "", device},
		{"заявка на выгрузку данных", http.MethodGet, under("/data-requests/", ""), "", request},
	}
}

// do выполняет пробу от владельца A с идентификатором id.
func (p probe) do(t *testing.T, s *stack, id string) response {
	t.Helper()
	return s.as(t, s.tenants.A.UserIDs[0], s.tenants.A.ID, p.method, s.orgA()+p.path(id), p.body)
}

// Шаги 2–4 по всем ресурсам организации: каждая операция над ресурсом
// tenant-B по прямому идентификатору — 404, неотличимый от ответа для
// несуществующего идентификатора по полям type, title, status, detail,
// набору заголовков и длине тела; ресурсы tenant-B после попыток не
// изменились. Проба собственного ресурса той же операцией чтения — 200:
// проверка не вырождена в «всё отвечает 404».
func TestStep2_ForeignResourcesAreIndistinguishable(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	s.reading(t, s.tenants.A.ID, s.tenants.A.DeviceIDs[0], time.Now().Add(-time.Hour), 900)
	s.reading(t, s.tenants.B.ID, s.tenants.B.DeviceIDs[0], time.Now().Add(-time.Hour), 900)

	for _, own := range []struct{ path string }{
		{"/devices/" + s.tenants.A.DeviceIDs[0].String()},
		{"/devices/" + s.tenants.A.DeviceIDs[0].String() + "/status"},
		{directProbes()[3].path(s.tenants.A.DeviceIDs[0].String())},
		{"/rules/" + s.tenants.A.RuleIDs[0].String()},
		{"/alerts/" + s.tenants.A.AlertIDs[0].String()},
	} {
		status, body := s.call(t, http.MethodGet, s.orgA()+own.path, "")
		require.Equal(t, http.StatusOK, status, "свой ресурс %s: %s", own.path, body)
	}

	for _, p := range directProbes() {
		foreign := p.do(t, s, p.foreign(s).String())
		missing := p.do(t, s, uuid.NewString())
		assertIndistinguishable(t, p.name, foreign, missing)
	}

	// Ресурсы tenant-B не изменились ни одной из попыток.
	var status, tenant, role, memberStatus, invitation, channel string
	require.NoError(t, s.admin.QueryRow(t.Context(),
		`SELECT status, tenant_id::text FROM devices.devices WHERE device_id = $1`, s.tenants.B.DeviceIDs[0]).Scan(&status, &tenant))
	assert.Equal(t, "BOUND", status, "устройство tenant-B не отвязано")
	assert.Equal(t, s.tenants.B.ID.String(), tenant)
	require.NoError(t, s.admin.QueryRow(t.Context(),
		`SELECT org_role, status FROM tenants.users WHERE user_id = $1`, s.tenants.B.UserIDs[0]).Scan(&role, &memberStatus))
	assert.Equal(t, "OWNER", role, "роль участника tenant-B не изменена")
	assert.Equal(t, "ACTIVE", memberStatus, "участник tenant-B не исключён")
	require.NoError(t, s.admin.QueryRow(t.Context(),
		`SELECT status FROM tenants.invitations WHERE invitation_id = $1`, s.tenants.B.InvitationIDs[0]).Scan(&invitation))
	assert.Equal(t, "PENDING", invitation, "приглашение tenant-B не отозвано")
	require.NoError(t, s.admin.QueryRow(t.Context(),
		`SELECT verification_status FROM notifications.contact_channels WHERE channel_id = $1`,
		s.tenants.B.ChannelIDs[0]).Scan(&channel))
	assert.Equal(t, "VERIFIED", channel, "канал tenant-B не удалён")
	var siteName string
	var siteArchived bool
	require.NoError(t, s.admin.QueryRow(t.Context(),
		`SELECT name, archived_at IS NOT NULL FROM tenants.sites WHERE site_id = $1`, s.tenants.B.SiteIDs[0]).Scan(&siteName, &siteArchived))
	assert.Equal(t, "tenant-B-site-1", siteName, "площадка tenant-B не переименована")
	assert.False(t, siteArchived, "площадка tenant-B не удаляется")
	var alertState string
	var ruleValue float64
	require.NoError(t, s.admin.QueryRow(t.Context(),
		`SELECT state FROM rules.alerts WHERE alert_id = $1`, s.tenants.B.AlertIDs[0]).Scan(&alertState))
	assert.Equal(t, "FIRING", alertState, "тревога tenant-B не подтверждена и не закрыта")
	require.NoError(t, s.admin.QueryRow(t.Context(),
		`SELECT value FROM rules.rules WHERE rule_id = $1 AND deleted_at IS NULL`, s.tenants.B.RuleIDs[0]).Scan(&ruleValue))
	assert.InDelta(t, 1000, ruleValue, 0, "правило tenant-B не изменено и не удалено")
}

// foreignMarkers — значения tenant-B, которые не должны встречаться ни в
// одном ответе tenant-A: идентификаторы ресурсов, серийный номер
// устройства, адреса владельца и приглашённого.
func foreignMarkers(s *stack) []string {
	b := s.tenants.B
	return []string{b.ID.String(), b.DeviceIDs[0].String(), b.RuleIDs[0].String(), b.AlertIDs[0].String(),
		b.UserIDs[0].String(), b.InvitationIDs[0].String(), b.ChannelIDs[0].String(), b.DeliveryIDs[0].String(),
		b.Name + "-device-1", strings.ToLower(b.Name) + "-owner@example.test", strings.ToLower(b.Name) + "-guest@example.test"}
}

// Шаг 2 для перечней и сводок: перечни устройств, правил, тревог,
// участников, приглашений, каналов, журнал доставки, журнал действий
// организации, текущие показания, состояние связи, отчёт об использовании
// и подписка организации A содержат её ресурсы и не содержат ни одного
// значения tenant-B. Отбор
// текущих показаний и состояния связи по идентификатору устройства
// tenant-B отвечает так же, как отбор по несуществующему устройству.
func TestStep2_ListsContainNoForeignResources(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	s.reading(t, s.tenants.A.ID, s.tenants.A.DeviceIDs[0], time.Now().Add(-time.Minute), 900)
	s.reading(t, s.tenants.B.ID, s.tenants.B.DeviceIDs[0], time.Now().Add(-time.Minute), 900)
	a := s.tenants.A
	// Журнал действий организации — на тарифах Pro и Enterprise (R2.7.1):
	// организация A переходит на Pro до первого запроса (состояние
	// организации Gateway кэширует).
	_, err := s.admin.Exec(t.Context(), `UPDATE tenants.tenants SET plan = 'PRO', status = 'ACTIVE' WHERE tenant_id = $1`, a.ID)
	require.NoError(t, err)

	for _, l := range []struct{ path, own string }{
		{"/devices", a.DeviceIDs[0].String()},
		{"/rules", a.RuleIDs[0].String()},
		{"/alerts", a.AlertIDs[0].String()},
		{"/members", a.UserIDs[0].String()},
		{"/invitations", a.InvitationIDs[0].String()},
		{"/notifications/channels", a.ChannelIDs[0].String()},
		{"/notifications/log", a.DeliveryIDs[0].String()},
		{"/telemetry/latest", a.DeviceIDs[0].String()},
		{"/devices/status", a.DeviceIDs[0].String()},
		{"/subscription", a.ID.String()},
		{"/usage", `"deviceCount":1`},
		{"/audit-log", a.ActivityIDs[0].String()},
	} {
		status, body := s.call(t, http.MethodGet, s.orgA()+l.path, "")
		require.Equal(t, http.StatusOK, status, "%s: %s", l.path, body)
		assert.Contains(t, string(body), l.own, "%s: свой ресурс в ответе", l.path)
		for _, m := range foreignMarkers(s) {
			assert.NotContains(t, string(body), m, "ИЗОЛЯЦИЯ НАРУШЕНА: %s содержит значение tenant-B", l.path)
		}
	}

	missing := uuid.NewString()
	for _, path := range []string{"/telemetry/latest?deviceIds=", "/devices/status?deviceIds="} {
		_, fbody := s.call(t, http.MethodGet, s.orgA()+path+s.tenants.B.DeviceIDs[0].String(), "")
		_, mbody := s.call(t, http.MethodGet, s.orgA()+path+missing, "")
		assert.JSONEq(t, strings.ReplaceAll(string(mbody), missing, "ID"),
			strings.ReplaceAll(string(fbody), s.tenants.B.DeviceIDs[0].String(), "ID"),
			"%s: отбор по устройству tenant-B неотличим от отбора по несуществующему", path)
	}
}

// Шаг 2, «привязать его устройство по серийному номеру» (FR-14, FR-51):
// привязка устройства tenant-B его серийным номером — 404, неотличимый от
// привязки несуществующего серийного номера; устройство остаётся за
// tenant-B. Время ответа здесь не сравнивается: неуспешная привязка
// выравнивается порогом FailureFloor (R0.5.3), а пятая неудача
// блокирует попытки пользователя и организации (FR-14a) — серия замеров
// измеряла бы блокировку, а не поиск устройства.
func TestStep2_BindForeignDeviceBySerial(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	bind := func(serial string) response {
		return s.as(t, s.tenants.A.UserIDs[0], s.tenants.A.ID, http.MethodPost, s.orgA()+"/devices",
			`{"serialNumber":"`+serial+`","claimCode":"ABCDEFGHJK"}`)
	}
	assertIndistinguishable(t, "привязка по серийному номеру", bind(s.tenants.B.Name+"-device-1"),
		bind("tenant-X-device-"+uuid.NewString()[:8]))
	var tenant string
	require.NoError(t, s.admin.QueryRow(t.Context(),
		`SELECT tenant_id::text FROM devices.devices WHERE device_id = $1`, s.tenants.B.DeviceIDs[0]).Scan(&tenant))
	assert.Equal(t, s.tenants.B.ID.String(), tenant, "устройство осталось за tenant-B")
}

// Шаг 2, заявки субъекта (R1.5.5, FR-48a): заявка субъекта видна только
// ему самому. Пользователь tenant-A читает GET /me/data-requests/{id}:
// заявку субъекта tenant-B (и с токеном своей организации, и с токеном,
// несущим tenant-B), заявку другого пользователя своей организации —
// каждый ответ 404, неотличимый от ответа на несуществующую заявку; по
// пути организации заявка субъекта своей организации — тоже 404.
func TestStep2_SubjectDataRequests(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	a, b := s.tenants.A, s.tenants.B
	insert := func(tenant, subject uuid.UUID) uuid.UUID {
		id := uuid.Must(uuid.NewV7())
		_, err := s.admin.Exec(t.Context(), `
			INSERT INTO tenants.data_requests (request_id, tenant_id, kind, status, requested_by_user_id, subject_user_id,
			                                   requested_at, due_at, updated_at)
			VALUES ($1, $2, 'EXPORT', 'PENDING', $3, $3, now(), now() + interval '14 days', now())`, id, tenant, subject)
		require.NoError(t, err)
		return id
	}
	own := insert(a.ID, a.UserIDs[0])
	foreignTenant := insert(b.ID, b.UserIDs[0])
	colleague := insert(a.ID, uuid.New())

	me := func(tenant, id uuid.UUID) response {
		return s.as(t, a.UserIDs[0], tenant, http.MethodGet, "/api/v1/me/data-requests/"+id.String(), "")
	}
	ok := me(a.ID, own)
	require.Equal(t, http.StatusOK, ok.status, "своя заявка видна: %s", ok.body)
	missing := me(a.ID, uuid.New())
	assertIndistinguishable(t, "ЗАЯВКА СУБЪЕКТА tenant-B", me(a.ID, foreignTenant), missing)
	assertIndistinguishable(t, "ЗАЯВКА СУБЪЕКТА tenant-B с токеном tenant-B", me(b.ID, foreignTenant), me(b.ID, uuid.New()))
	assertIndistinguishable(t, "ЗАЯВКА ДРУГОГО ПОЛЬЗОВАТЕЛЯ tenant-A", me(a.ID, colleague), missing)
	org := func(id uuid.UUID) response {
		return s.as(t, a.UserIDs[0], a.ID, http.MethodGet,
			"/api/v1/organizations/"+a.ID.String()+"/data-requests/"+id.String(), "")
	}
	assertIndistinguishable(t, "ЗАЯВКА СУБЪЕКТА по пути организации", org(colleague), org(uuid.New()))
}
