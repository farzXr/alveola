package httpin_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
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

// rule — правило устройства device организации tenant в форме порта.
func rule(tenant, device uuid.UUID) monitoringport.ThresholdRule {
	at := time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)
	return monitoringport.ThresholdRule{RuleID: uuid.New(), TenantID: tenant, DeviceID: device,
		Metric: monitoringport.RuleMetricCO2PPM, Operator: monitoringport.OperatorGT, Value: 1000,
		Scope: monitoringport.RuleScopeDevice, ForDurationSec: 60, RepeatIntervalSec: 900,
		Severity: monitoringport.RuleSeverityWarning, Enabled: true, CreatedAt: at, UpdatedAt: at, ETag: `"v1"`}
}

// US-501 (Gateway): Admin задаёт правило «co2_ppm > 1000» для своего
// устройства — 201, Location правила; организация — из токена, право
// device.manage — на устройстве тела; необязательные поля, не заданные
// клиентом, не передаются порту (умолчания — в модуле); ответ — в форме
// ThresholdRule (вариант device, effectiveSiteId null).
func TestCreateRule_Created(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgAdmin)
	tenant, user, device := uuid.New(), uuid.New(), uuid.New()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil).Once()
	created := rule(tenant, device)
	e.rules.EXPECT().CreateRule(mock.Anything, monitoringport.CreateRuleRequest{TenantID: tenant,
		Scope: monitoringport.RuleScopeDevice, DeviceID: device, Metric: monitoringport.RuleMetricCO2PPM,
		Operator: monitoringport.OperatorGT, Value: 1000, CreatedByUserID: user}).
		Return(monitoringport.CreateRuleResponse{Rule: created}, nil).Once()

	status, h, body := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/rules", e.idp.Token(t, user, tenant),
		`{"scope":"device","deviceId":"`+device.String()+`","metric":"co2Ppm","operator":"gt","value":1000}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	assert.Equal(t, "/api/v1/organizations/"+tenant.String()+"/rules/"+created.RuleID.String(), h.Get("Location"))
	assert.JSONEq(t, `{"id":"`+created.RuleID.String()+`","scope":"device","deviceId":"`+device.String()+`",
		"metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":60,"repeatIntervalSec":900,"severity":"warning",
		"enabled":true,"effectiveSiteId":null,"createdAt":"2026-10-04T09:00:00Z","updatedAt":"2026-10-04T09:00:00Z"}`,
		string(body))
}

// Значения перечислений и границы — по схеме контракта (422 с полями) до
// порта; дробная температура передаётся без потери точности (float64:
// 22.4, а не 22.399999618530273); правило площадки — 404 (площадок до
// R1.3 нет).
func TestCreateRule_ValidationAndPrecision(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgAdmin)
	tenant, user, device := uuid.New(), uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	path := "/api/v1/organizations/" + tenant.String() + "/rules"

	status, _, body := e.do(t, http.MethodPost, path, token,
		`{"scope":"device","deviceId":"`+device.String()+`","metric":"pm25","operator":"eq","value":1,"forDurationSec":90000}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, string(body))
	for _, field := range []string{"/metric", "/operator", "/forDurationSec"} {
		assert.Contains(t, string(body), `"pointer":"`+field+`"`)
	}

	status, _, body = e.do(t, http.MethodPost, path, token,
		`{"scope":"site","siteId":"`+uuid.NewString()+`","metric":"co2Ppm","operator":"gt","value":1000}`)
	require.Equal(t, http.StatusNotFound, status, string(body))

	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil).Once()
	e.rules.EXPECT().CreateRule(mock.Anything, mock.MatchedBy(func(r monitoringport.CreateRuleRequest) bool {
		return r.Value == 22.4 && r.HysteresisValue != nil && *r.HysteresisValue == 22.1 &&
			r.ForDurationSec != nil && *r.ForDurationSec == 0 && r.Severity == monitoringport.RuleSeverityCritical
	})).Return(monitoringport.CreateRuleResponse{Rule: rule(tenant, device)}, nil).Once()
	status, _, body = e.do(t, http.MethodPost, path, token, `{"scope":"device","deviceId":"`+device.String()+
		`","metric":"temperatureC","operator":"gte","value":22.4,"hysteresisValue":22.1,"forDurationSec":0,"severity":"critical"}`)
	require.Equal(t, http.StatusCreated, status, string(body))
}

// Устройство чужой организации — 404 до порта (право на устройство не
// вычисляется); наблюдателю создавать правила нельзя — 403; исчерпанный
// предел правил — 429 quota-exceeded с ресурсом rules.
func TestCreateRule_ForeignForbiddenQuota(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgAdmin)
	tenant, user, foreign, own := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	path := "/api/v1/organizations/" + tenant.String() + "/rules"
	// Право manage не вычислено, затем проверяется видимость (view) — оба
	// раза источник принадлежности устройство не находит.
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(foreign)).Return(authz.Placement{}, false, nil).Times(2)
	status, _, body := e.do(t, http.MethodPost, path, token,
		`{"scope":"device","deviceId":"`+foreign.String()+`","metric":"co2Ppm","operator":"gt","value":1000}`)
	require.Equal(t, http.StatusNotFound, status, string(body))

	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(own)).Return(authz.Placement{}, true, nil).Once()
	e.rules.EXPECT().CreateRule(mock.Anything, mock.Anything).Return(monitoringport.CreateRuleResponse{},
		apperr.OverQuota(apperr.Quota{Resource: "rules", Current: 3, Limit: 3}, errors.New("x"), "правил на устройство — 3 из 3")).Once()
	status, _, body = e.do(t, http.MethodPost, path, token,
		`{"scope":"device","deviceId":"`+own.String()+`","metric":"co2Ppm","operator":"gt","value":1000}`)
	require.Equal(t, http.StatusTooManyRequests, status, string(body))
	assert.Equal(t, map[string]any{"resource": "rules", "current": float64(3), "limit": float64(3)}, problemOf(t, body)["quota"])

	viewer := newEnv(t)
	viewer.role(authz.OrgViewer)
	viewer.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(own)).Return(authz.Placement{}, true, nil).Times(2)
	status, _, body = viewer.do(t, http.MethodPost, path, viewer.idp.Token(t, user, tenant),
		`{"scope":"device","deviceId":"`+own.String()+`","metric":"co2Ppm","operator":"gt","value":1000}`)
	require.Equal(t, http.StatusForbidden, status, string(body))
}

// Шаг 2 набора изоляции (10-test-strategy.md, раздел 5; Gateway):
// правило чужой организации читается, изменяется и удаляется с тем же
// ответом 404, что несуществующее (type, title, status, detail), и
// изменяющий порт не вызывается.
func TestRules_ForeignIsIndistinguishable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user := uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	foreign, missing := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{foreign, missing} {
		e.rules.EXPECT().GetRule(mock.Anything, monitoringport.GetRuleRequest{RuleID: id, TenantID: tenant}).
			Return(monitoringport.GetRuleResponse{}, apperr.Wrap(apperr.NotFound, errors.New("правило не найдено")))
	}
	base := "/api/v1/organizations/" + tenant.String() + "/rules/"
	var bodies []map[string]any
	for _, id := range []string{foreign.String(), missing.String(), "not-a-uuid"} {
		for _, req := range []struct{ method, body string }{
			{http.MethodGet, ""}, {http.MethodPatch, `{"value":1}`}, {http.MethodDelete, ""},
		} {
			r, err := http.NewRequestWithContext(t.Context(), req.method, e.srv.URL+base+id, strings.NewReader(req.body))
			require.NoError(t, err)
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Idempotency-Key", uuid.NewString())
			r.Header.Set("If-Match", `"v1"`)
			resp, err := http.DefaultClient.Do(r)
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, http.StatusNotFound, resp.StatusCode, "%s %s: %s", req.method, id, body)
			bodies = append(bodies, problemOf(t, body))
		}
	}
	for _, b := range bodies[1:] {
		assert.Equal(t, bodies[0], b)
	}
}

// FR-52: изменение — только поля тела; null у гистерезиса, выдержки и
// периода — сброс к умолчанию; If-Match передаётся порту, новая версия —
// в ETag; без полей — 422; устаревшая версия — 412.
func TestUpdateRule(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgAdmin)
	tenant, user, device := uuid.New(), uuid.New(), uuid.New()
	current := rule(tenant, device)
	e.rules.EXPECT().GetRule(mock.Anything, monitoringport.GetRuleRequest{RuleID: current.RuleID, TenantID: tenant}).
		Return(monitoringport.GetRuleResponse{Rule: current}, nil)
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil)
	updated := current
	updated.Value, updated.ETag = 1200, `"v2"`
	e.rules.EXPECT().UpdateRule(mock.Anything, monitoringport.UpdateRuleRequest{
		RuleID: current.RuleID, TenantID: tenant,
		Rule: monitoringport.ThresholdRule{Value: 1200, ForDurationSec: monitoringport.DefaultForDurationSec,
			RepeatIntervalSec: 600},
		UpdateMask: []string{monitoringport.FieldValue, monitoringport.FieldHysteresisValue,
			monitoringport.FieldForDurationSec, monitoringport.FieldRepeatIntervalSec},
		IfMatch: `"v1"`, ChangedByUserID: user,
	}).Return(monitoringport.UpdateRuleResponse{Rule: updated}, nil).Once()
	e.rules.EXPECT().UpdateRule(mock.Anything, mock.MatchedBy(func(r monitoringport.UpdateRuleRequest) bool {
		return r.IfMatch == `"stale"`
	})).Return(monitoringport.UpdateRuleResponse{}, apperr.Explained(apperr.PreconditionFailed, errors.New("x"),
		"Правило изменено другим запросом.")).Once()

	path := "/api/v1/organizations/" + tenant.String() + "/rules/" + current.RuleID.String()
	patch := func(ifMatch, body string) (int, http.Header, []byte) {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodPatch, e.srv.URL+path, strings.NewReader(body))
		require.NoError(t, err)
		r.Header.Set("Authorization", "Bearer "+e.idp.Token(t, user, tenant))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", uuid.NewString())
		r.Header.Set("If-Match", ifMatch)
		resp, err := http.DefaultClient.Do(r)
		require.NoError(t, err)
		out, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, resp.Header, out
	}
	status, h, body := patch(`"v1"`, `{"value":1200,"hysteresisValue":null,"forDurationSec":null,"repeatIntervalSec":600}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Equal(t, `"v2"`, h.Get("ETag"))
	assert.Contains(t, string(body), `"value":1200`)

	status, _, body = patch(`"v1"`, `{}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, string(body))
	status, _, body = patch(`"v1"`, `{"forDurationSec":1.5}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, "дробные секунды: %s", body)
	status, _, body = patch(`"v1"`, `{"forDurationSec":"60"}`)
	require.Equal(t, http.StatusBadRequest, status, "не число: %s", body)
	status, _, body = patch(`"stale"`, `{"value":900}`)
	require.Equal(t, http.StatusPreconditionFailed, status, string(body))
	assert.Equal(t, "https://api.alveola.ru/problems/precondition-failed", problemOf(t, body)["type"])
}

// Карточка правила — с ETag; удаление — 204; перечень — страница,
// фильтр устройства; фильтр устройства не-UUID — пустой перечень без
// обращения к порту.
func TestRules_GetDeleteList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgAdmin)
	tenant, user, device := uuid.New(), uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	current := rule(tenant, device)
	e.rules.EXPECT().GetRule(mock.Anything, monitoringport.GetRuleRequest{RuleID: current.RuleID, TenantID: tenant}).
		Return(monitoringport.GetRuleResponse{Rule: current}, nil)
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil)
	path := "/api/v1/organizations/" + tenant.String() + "/rules"

	status, h, body := e.get(t, path+"/"+current.RuleID.String(), token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Equal(t, `"v1"`, h.Get("ETag"))

	e.rules.EXPECT().DeleteRule(mock.Anything, monitoringport.DeleteRuleRequest{RuleID: current.RuleID, TenantID: tenant,
		DeletedByUserID: user}).
		Return(monitoringport.DeleteRuleResponse{Deleted: true}, nil).Once()
	status, _, body = e.do(t, http.MethodDelete, path+"/"+current.RuleID.String(), token, "")
	require.Equal(t, http.StatusNoContent, status, string(body))

	e.rules.EXPECT().ListRules(mock.Anything, monitoringport.ListRulesRequest{TenantID: tenant, DeviceID: device,
		Page: monitoringport.PageRequest{Limit: 1}}).
		Return(monitoringport.ListRulesResponse{Rules: []monitoringport.ThresholdRule{current},
			Page: monitoringport.PageResponse{NextCursor: current.RuleID.String()}}, nil).Once()
	status, _, body = e.get(t, path+"?deviceId="+device.String()+"&limit=1", token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"nextCursor":"`+current.RuleID.String()+`"`)
	assert.Contains(t, string(body), `"id":"`+current.RuleID.String()+`"`)

	status, _, body = e.get(t, path+"?deviceId=not-a-uuid", token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[]}`, string(body))
}
