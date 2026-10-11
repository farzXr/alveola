package httpin_test

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// thresholdAlert — открытая тревога по правилу на устройстве device.
func thresholdAlert(tenant, device uuid.UUID) monitoringport.Alert {
	return monitoringport.Alert{ID: uuid.New(), TenantID: tenant, DeviceID: device, RuleID: uuid.New(),
		Kind: monitoringport.KindThresholdBreach, State: monitoringport.AlertStateFiring,
		Severity: monitoringport.RuleSeverityWarning, Metric: monitoringport.RuleMetricTemperatureC,
		Value: 22.4, Threshold: 22.4, Seq: 3, TriggeredAt: time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)}
}

// US-508 (Gateway): карточка тревоги — с идентификатором, присвоенным
// Monitoring & Rules (FR-22c), снимками метрики, значения и порога
// (22.4 без хвоста float32) и правом device.view на устройстве тревоги.
func TestGetAlert_OK(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, device := uuid.New(), uuid.New(), uuid.New()
	a := thresholdAlert(tenant, device)
	e.rules.EXPECT().GetAlert(mock.Anything, monitoringport.GetAlertRequest{AlertID: a.ID, TenantID: tenant}).
		Return(monitoringport.GetAlertResponse{Alert: a}, nil).Once()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil).Once()

	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/alerts/"+a.ID.String(), e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"id":"`+a.ID.String()+`","deviceId":"`+device.String()+`","siteId":null,
		"ruleId":"`+a.RuleID.String()+`","kind":"thresholdBreach","state":"firing","severity":"warning",
		"metric":"temperatureC","value":22.4,"threshold":22.4,"repeatIndex":0,"triggeredAt":"2026-10-04T09:00:00Z"}`,
		string(body))
}

// Шаг 2 набора изоляции (Gateway): тревога чужой организации и тревога
// устройства вне области действия — тот же 404, что несуществующая и
// неразбираемый идентификатор.
func TestGetAlert_ForeignIsIndistinguishable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user := uuid.New(), uuid.New()
	foreign, missing := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{foreign, missing} {
		e.rules.EXPECT().GetAlert(mock.Anything, monitoringport.GetAlertRequest{AlertID: id, TenantID: tenant}).
			Return(monitoringport.GetAlertResponse{}, apperr.Wrap(apperr.NotFound, errors.New("тревога не найдена"))).Once()
	}
	outOfScope := thresholdAlert(tenant, uuid.New())
	e.rules.EXPECT().GetAlert(mock.Anything, monitoringport.GetAlertRequest{AlertID: outOfScope.ID, TenantID: tenant}).
		Return(monitoringport.GetAlertResponse{Alert: outOfScope}, nil).Once()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(outOfScope.DeviceID)).Return(authz.Placement{}, false, nil).Once()

	token := e.idp.Token(t, user, tenant)
	var bodies []map[string]any
	for _, id := range []string{foreign.String(), missing.String(), outOfScope.ID.String(), "not-a-uuid"} {
		status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/alerts/"+id, token)
		require.Equal(t, http.StatusNotFound, status, string(body))
		bodies = append(bodies, problemOf(t, body))
	}
	for _, b := range bodies[1:] {
		assert.Equal(t, bodies[0], b)
	}
}

// Журнал тревог: фильтры состояния, устройства, интервала и площадок —
// порту; тревога о потере связи — без правила, метрики, значения и
// порога, с причиной (R1.2.5); пустой интервал и фильтр устройства не-UUID — пустой журнал без
// обращения к порту; неизвестное состояние — 400.
func TestListAlerts_Filters(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, device, site := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	offline := monitoringport.Alert{ID: uuid.New(), TenantID: tenant, DeviceID: device, SiteID: site,
		Kind: monitoringport.KindDeviceOffline, State: monitoringport.AlertStateResolved,
		Severity: monitoringport.RuleSeverityWarning, TriggeredAt: from, ResolvedAt: from.Add(time.Hour),
		Resolution: monitoringport.ResolutionDeviceOnline, OfflineReason: monitoringport.OfflineNotReturned}
	e.rules.EXPECT().ListAlerts(mock.Anything, monitoringport.ListAlertsRequest{
		TenantID: tenant, DeviceID: device,
		States:     []monitoringport.AlertState{monitoringport.AlertStateFiring, monitoringport.AlertStateResolved},
		Range:      monitoringport.TimeRange{From: from, To: to},
		SiteFilter: monitoringport.SiteFilter{SiteIDs: []uuid.UUID{site}, IncludeUnassigned: true},
		Page:       monitoringport.PageRequest{Limit: 10},
	}).Return(monitoringport.ListAlertsResponse{Alerts: []monitoringport.Alert{offline},
		Page: monitoringport.PageResponse{NextCursor: offline.ID.String()}}, nil).Once()

	token := e.idp.Token(t, user, tenant)
	base := "/api/v1/organizations/" + tenant.String() + "/alerts"
	q := url.Values{"state": {"firing", "resolved"}, "deviceId": {device.String()}, "from": {from.Format(time.RFC3339)},
		"to": {to.Format(time.RFC3339)}, "siteIds": {site.String()}, "includeUnassigned": {"true"}, "limit": {"10"}}
	status, _, body := e.get(t, base+"?"+q.Encode(), token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[{"id":"`+offline.ID.String()+`","deviceId":"`+device.String()+`","siteId":"`+site.String()+`",
		"kind":"deviceOffline","state":"resolved","resolution":"deviceOnline","severity":"warning","repeatIndex":0,
		"triggeredAt":"2026-10-01T00:00:00Z","resolvedAt":"2026-10-01T01:00:00Z",
		"offlineReason":"notReturnedAfterMaintenance"}],"nextCursor":"`+offline.ID.String()+`"}`,
		string(body))

	for _, query := range []string{"from=" + to.Format(time.RFC3339) + "&to=" + from.Format(time.RFC3339), "deviceId=not-a-uuid"} {
		status, _, body = e.get(t, base+"?"+query, token)
		require.Equal(t, http.StatusOK, status, string(body))
		assert.JSONEq(t, `{"items":[]}`, string(body), query)
	}
	status, _, body = e.get(t, base+"?state=open", token)
	assert.Equal(t, http.StatusBadRequest, status, string(body))
}

// US-602 (Gateway): подтверждение — право device.acknowledge на
// устройстве тревоги; подтверждающий — пользователь токена; ответ —
// тревога в acknowledged с подтвердившим. Наблюдателю — 403 без вызова
// порта; закрытая тревога — 409 с пояснением; тревога чужой
// организации — 404, как несуществующая.
func TestAcknowledgeAlert(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgOperator)
	tenant, user, device := uuid.New(), uuid.New(), uuid.New()
	a := thresholdAlert(tenant, device)
	e.rules.EXPECT().GetAlert(mock.Anything, monitoringport.GetAlertRequest{AlertID: a.ID, TenantID: tenant}).
		Return(monitoringport.GetAlertResponse{Alert: a}, nil)
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil)
	acked := a
	acked.State, acked.AcknowledgedBy, acked.AcknowledgedAt = monitoringport.AlertStateAcknowledged, user,
		a.TriggeredAt.Add(time.Minute)
	e.rules.EXPECT().AcknowledgeAlert(mock.Anything, monitoringport.AcknowledgeAlertRequest{AlertID: a.ID,
		TenantID: tenant, AcknowledgedByUserID: user}).Return(monitoringport.AcknowledgeAlertResponse{Alert: acked}, nil).Once()

	path := "/api/v1/organizations/" + tenant.String() + "/alerts/" + a.ID.String() + "/ack"
	status, _, body := e.do(t, http.MethodPost, path, e.idp.Token(t, user, tenant), "")
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"state":"acknowledged"`)
	assert.Contains(t, string(body), `"acknowledgedByUserId":"`+user.String()+`"`)
	assert.Contains(t, string(body), `"acknowledgedAt":"2026-10-04T09:01:00Z"`)

	e.rules.EXPECT().AcknowledgeAlert(mock.Anything, mock.Anything).Return(monitoringport.AcknowledgeAlertResponse{},
		apperr.Explained(apperr.Conflict, errors.New("x"), "Тревога уже закрыта: подтверждать нечего.")).Once()
	status, _, body = e.do(t, http.MethodPost, path, e.idp.Token(t, user, tenant), "")
	require.Equal(t, http.StatusConflict, status, string(body))
	assert.Equal(t, "Тревога уже закрыта: подтверждать нечего.", problemOf(t, body)["detail"])

	viewer := newEnv(t)
	viewer.role(authz.OrgViewer)
	viewer.rules.EXPECT().GetAlert(mock.Anything, mock.Anything).Return(monitoringport.GetAlertResponse{Alert: a}, nil).Once()
	viewer.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil).Times(2)
	status, _, body = viewer.do(t, http.MethodPost, path, viewer.idp.Token(t, user, tenant), "")
	require.Equal(t, http.StatusForbidden, status, "наблюдатель не подтверждает: %s", body)

	foreign, missing := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{foreign, missing} {
		e.rules.EXPECT().GetAlert(mock.Anything, monitoringport.GetAlertRequest{AlertID: id, TenantID: tenant}).
			Return(monitoringport.GetAlertResponse{}, apperr.Wrap(apperr.NotFound, errors.New("тревога не найдена"))).Once()
	}
	fs, _, fbody := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/alerts/"+foreign.String()+"/ack",
		e.idp.Token(t, user, tenant), "")
	ms, _, mbody := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/alerts/"+missing.String()+"/ack",
		e.idp.Token(t, user, tenant), "")
	require.Equal(t, http.StatusNotFound, fs)
	require.Equal(t, http.StatusNotFound, ms)
	assert.Equal(t, problemOf(t, mbody), problemOf(t, fbody))
}

// US-506 (Gateway): ручное закрытие — право device.acknowledge на
// устройстве тревоги; закрывающий — пользователь токена, комментарий —
// из тела; ответ — тревога в resolved с основанием manual, закрывшим и
// комментарием. Комментарий вне 3–500 символов — 422 модуля; закрытая
// тревога — 409; запрос без тела — 400 без вызова порта;
// наблюдателю — 403; тревога чужой организации — 404, как
// несуществующая.
func TestResolveAlert(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgOperator)
	tenant, user, device := uuid.New(), uuid.New(), uuid.New()
	a := thresholdAlert(tenant, device)
	e.rules.EXPECT().GetAlert(mock.Anything, monitoringport.GetAlertRequest{AlertID: a.ID, TenantID: tenant}).
		Return(monitoringport.GetAlertResponse{Alert: a}, nil)
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil)
	resolved := a
	resolved.State, resolved.Resolution, resolved.ResolvedAt = monitoringport.AlertStateResolved,
		monitoringport.ResolutionManual, a.TriggeredAt.Add(time.Hour)
	resolved.ResolvedBy, resolved.ResolutionComment = user, "Датчик снят"
	e.rules.EXPECT().ResolveAlert(mock.Anything, monitoringport.ResolveAlertRequest{AlertID: a.ID, TenantID: tenant,
		ResolvedByUserID: user, Comment: "Датчик снят"}).Return(monitoringport.ResolveAlertResponse{Alert: resolved}, nil).Once()

	path := "/api/v1/organizations/" + tenant.String() + "/alerts/" + a.ID.String() + "/resolve"
	token := e.idp.Token(t, user, tenant)
	status, _, body := e.do(t, http.MethodPost, path, token, `{"comment":"Датчик снят"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"state":"resolved"`)
	assert.Contains(t, string(body), `"resolution":"manual"`)
	assert.Contains(t, string(body), `"resolvedByUserId":"`+user.String()+`"`)
	assert.Contains(t, string(body), `"resolutionComment":"Датчик снят"`)
	assert.Contains(t, string(body), `"resolvedAt":"2026-10-04T10:00:00Z"`)

	e.rules.EXPECT().ResolveAlert(mock.Anything, mock.Anything).Return(monitoringport.ResolveAlertResponse{},
		apperr.InvalidInput(apperr.Violation{Pointer: "/comment", Detail: "комментарий — от 3 до 500 символов",
			Code: "length"})).Once()
	status, _, body = e.do(t, http.MethodPost, path, token, `{"comment":"ок"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, string(body))

	e.rules.EXPECT().ResolveAlert(mock.Anything, mock.Anything).Return(monitoringport.ResolveAlertResponse{},
		apperr.Explained(apperr.Conflict, errors.New("x"), "Тревога уже закрыта.")).Once()
	status, _, body = e.do(t, http.MethodPost, path, token, `{"comment":"Датчик снят"}`)
	require.Equal(t, http.StatusConflict, status, string(body))
	assert.Equal(t, "Тревога уже закрыта.", problemOf(t, body)["detail"])

	status, _, body = e.do(t, http.MethodPost, path, token, "")
	require.Equal(t, http.StatusBadRequest, status, "тело обязательно: %s", body)

	viewer := newEnv(t)
	viewer.role(authz.OrgViewer)
	viewer.rules.EXPECT().GetAlert(mock.Anything, mock.Anything).Return(monitoringport.GetAlertResponse{Alert: a}, nil).Once()
	viewer.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil).Times(2)
	status, _, body = viewer.do(t, http.MethodPost, path, viewer.idp.Token(t, user, tenant), `{"comment":"Датчик снят"}`)
	require.Equal(t, http.StatusForbidden, status, "наблюдатель не закрывает: %s", body)

	foreign, missing := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{foreign, missing} {
		e.rules.EXPECT().GetAlert(mock.Anything, monitoringport.GetAlertRequest{AlertID: id, TenantID: tenant}).
			Return(monitoringport.GetAlertResponse{}, apperr.Wrap(apperr.NotFound, errors.New("тревога не найдена"))).Once()
	}
	fs, _, fbody := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/alerts/"+foreign.String()+"/resolve",
		token, `{"comment":"Датчик снят"}`)
	ms, _, mbody := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/alerts/"+missing.String()+"/resolve",
		token, `{"comment":"Датчик снят"}`)
	require.Equal(t, http.StatusNotFound, fs)
	require.Equal(t, http.StatusNotFound, ms)
	assert.Equal(t, problemOf(t, mbody), problemOf(t, fbody))
}
