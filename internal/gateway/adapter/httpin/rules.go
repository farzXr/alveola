package httpin

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/google/uuid"

	"alveola/api"
	"alveola/internal/gateway/app/tenantctx"
	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// Правила и права (authorization-model.md, раздел 1.1): правило не
// является сущностью схемы отношений — право проверяется на устройстве
// правила (device.view — чтение, device.manage — изменение). Порядок —
// сначала правило читается в организации (RLS), затем проверяется право
// на его устройство: правило чужой организации и правило устройства вне
// области действия неотличимы от несуществующего (404).

// Ошибки обработчиков правил.
var (
	errBadScope = errors.New("httpin: неизвестный уровень правила")
	errNoSites  = errors.New("httpin: правила площадки недоступны до появления площадок (R1.3)")
	errBadField = errors.New("httpin: поле частичного изменения правила не разбирается")
)

// CreateRule — POST /organizations/{orgId}/rules: пороговое правило
// устройства (FR-21, FR-21a; US-501; x-required-permission device.manage —
// на устройстве правила). Исчерпан предел правил на устройство — 429
// quota-exceeded с ресурсом rules (FR-24); устройство чужой организации и
// несуществующее — 404.
func (s *Server) CreateRule(ctx context.Context, req api.CreateRuleRequestObject) (api.CreateRuleResponseObject, error) {
	tc, err := tenantctx.Require(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	scope, err := req.Body.Discriminator()
	if err != nil {
		return nil, apperr.Wrap(apperr.BadRequest, err)
	}
	switch scope {
	case string(api.DeviceScopedRuleScopeDevice):
	case string(api.SiteScopedRuleScopeSite):
		// Площадок до R1.3 нет: любая площадка не найдена (FR-51), как
		// чужая. Проверять право на площадку нечем — источника площадок у
		// решений о доступе ещё нет.
		return nil, apperr.Wrap(apperr.NotFound, errNoSites)
	default:
		return nil, apperr.Wrap(apperr.BadRequest, errBadScope)
	}
	body, err := req.Body.AsDeviceScopedRule()
	if err != nil {
		return nil, apperr.Wrap(apperr.BadRequest, err)
	}
	in := monitoringport.CreateRuleRequest{
		TenantID: tc.TenantID, Scope: monitoringport.RuleScopeDevice, DeviceID: body.DeviceId,
		Value: body.Value, HysteresisValue: body.HysteresisValue, CreatedByUserID: tc.UserID,
	}
	var vs []apperr.Violation
	if in.Metric, err = enumOf(ruleMetric, string(body.Metric), "/metric"); err != nil {
		vs = append(vs, violationOf(err))
	}
	if in.Operator, err = enumOf(ruleOperator, string(body.Operator), "/operator"); err != nil {
		vs = append(vs, violationOf(err))
	}
	if body.Severity != nil {
		if in.Severity, err = enumOf(ruleSeverity, string(*body.Severity), "/severity"); err != nil {
			vs = append(vs, violationOf(err))
		}
	}
	if body.ForDurationSec != nil {
		v, err := forDurationSec(*body.ForDurationSec)
		if err != nil {
			vs = append(vs, violationOf(err))
		}
		in.ForDurationSec = &v
	}
	if body.RepeatIntervalSec != nil {
		v, err := repeatIntervalSec(*body.RepeatIntervalSec)
		if err != nil {
			vs = append(vs, violationOf(err))
		}
		in.RepeatIntervalSec = &v
	}
	if len(vs) > 0 {
		return nil, apperr.InvalidInput(vs...)
	}
	if err := authz.Require(ctx, s.authz, authz.Subject{TenantID: tc.TenantID, UserID: tc.UserID}, authz.PermManage,
		authz.Device(body.DeviceId)); err != nil {
		return nil, err
	}
	resp, err := s.rules.CreateRule(ctx, in)
	if err != nil {
		return nil, err
	}
	location := BaseURL + "/organizations/" + tc.TenantID.String() + "/rules/" + resp.Rule.RuleID.String()
	out, err := thresholdRule(resp.Rule)
	if err != nil {
		return nil, err
	}
	return api.CreateRule201JSONResponse{Body: out, Headers: api.CreateRule201ResponseHeaders{Location: &location}}, nil
}

// GetRule — GET /organizations/{orgId}/rules/{ruleId} (FR-52;
// x-required-permission device.view на устройстве правила). Ответ — с
// версией правила в ETag (для If-Match изменения).
func (s *Server) GetRule(ctx context.Context, req api.GetRuleRequestObject) (api.GetRuleResponseObject, error) {
	_, rule, err := s.authorizeRule(ctx, req.RuleId, authz.PermView)
	if err != nil {
		return nil, err
	}
	out, err := thresholdRule(rule)
	if err != nil {
		return nil, err
	}
	etag := rule.ETag
	return api.GetRule200JSONResponse{Body: out, Headers: api.GetRule200ResponseHeaders{ETag: &etag}}, nil
}

// ListRules — GET /organizations/{orgId}/rules (FR-52;
// x-required-permission organization.view). Фильтр устройства, не
// являющийся идентификатором, — пустой перечень: правил такого
// устройства нет (параметр — строка схемы, и отказ 400 на допустимое
// схемой значение контракт не описывает).
//
// Отбор по площадке — по effectiveSiteId (R1.3.7); носителю роли площадки
// — только правила доступных ему площадок (FR-57, принудительное сужение
// на сервере), правила нераспределённых устройств — нет (FR-10a).
func (s *Server) ListRules(ctx context.Context, req api.ListRulesRequestObject) (api.ListRulesResponseObject, error) {
	tc, sc, err := s.scoped(ctx)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	in := monitoringport.ListRulesRequest{TenantID: tc.TenantID, Page: monitoringport.PageRequest{Cursor: p.Cursor, Limit: p.Limit}}
	if req.Params.DeviceId != nil && *req.Params.DeviceId != "" {
		id, ok := filterID(*req.Params.DeviceId)
		if !ok {
			return api.ListRules200JSONResponse(api.ThresholdRuleList{Items: []api.ThresholdRule{}}), nil
		}
		in.DeviceID = id
	}
	var requested []uuid.UUID
	if req.Params.SiteIds != nil {
		requested = *req.Params.SiteIds
	}
	var ok bool
	if in.SiteIDs, in.IncludeUnassigned, ok = siteFilter(sc, requested, false); !ok {
		return api.ListRules200JSONResponse(api.ThresholdRuleList{Items: []api.ThresholdRule{}}), nil
	}
	resp, err := s.rules.ListRules(ctx, in)
	if err != nil {
		return nil, err
	}
	out := api.ThresholdRuleList{Items: make([]api.ThresholdRule, 0, len(resp.Rules)), NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, r := range resp.Rules {
		item, err := thresholdRule(r)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, item)
	}
	return api.ListRules200JSONResponse(out), nil
}

// UpdateRule — PATCH /organizations/{orgId}/rules/{ruleId}: частичное
// изменение (FR-52; x-required-permission device.manage на устройстве
// правила). Изменяются только поля тела; null у гистерезиса, выдержки и
// периода — возврат к значению по умолчанию. If-Match обязателен:
// устаревшая версия — 412 precondition-failed.
func (s *Server) UpdateRule(ctx context.Context, req api.UpdateRuleRequestObject) (api.UpdateRuleResponseObject, error) {
	tc, rule, err := s.authorizeRule(ctx, req.RuleId, authz.PermManage)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	src, mask, err := ruleUpdate(*req.Body)
	if err != nil {
		return nil, err
	}
	resp, err := s.rules.UpdateRule(ctx, monitoringport.UpdateRuleRequest{
		RuleID: rule.RuleID, TenantID: tc.TenantID, Rule: src, UpdateMask: mask, IfMatch: req.Params.IfMatch,
		ChangedByUserID: tc.UserID,
	})
	if err != nil {
		return nil, err
	}
	out, err := thresholdRule(resp.Rule)
	if err != nil {
		return nil, err
	}
	etag := resp.Rule.ETag
	return api.UpdateRule200JSONResponse{Body: out, Headers: api.UpdateRule200ResponseHeaders{ETag: &etag}}, nil
}

// DeleteRule — DELETE /organizations/{orgId}/rules/{ruleId} (FR-52;
// x-required-permission device.manage на устройстве правила).
func (s *Server) DeleteRule(ctx context.Context, req api.DeleteRuleRequestObject) (api.DeleteRuleResponseObject, error) {
	tc, rule, err := s.authorizeRule(ctx, req.RuleId, authz.PermManage)
	if err != nil {
		return nil, err
	}
	if _, err := s.rules.DeleteRule(ctx, monitoringport.DeleteRuleRequest{RuleID: rule.RuleID, TenantID: tc.TenantID,
		DeletedByUserID: tc.UserID}); err != nil {
		return nil, err
	}
	return api.DeleteRule204Response{}, nil
}

// authorizeRule — контекст организации, правило пути и право p на его
// устройство. Неразбираемый идентификатор, правило чужой организации и
// правило устройства вне области действия — один ответ 404.
func (s *Server) authorizeRule(ctx context.Context, raw string, p authz.Permission) (tenantctx.Context,
	monitoringport.ThresholdRule, error) {
	tc, err := tenantctx.Require(ctx)
	if err != nil {
		return tenantctx.Context{}, monitoringport.ThresholdRule{}, err
	}
	id, err := parseID(raw)
	if err != nil {
		return tenantctx.Context{}, monitoringport.ThresholdRule{}, err
	}
	resp, err := s.rules.GetRule(ctx, monitoringport.GetRuleRequest{RuleID: id, TenantID: tc.TenantID})
	if err != nil {
		return tenantctx.Context{}, monitoringport.ThresholdRule{}, err
	}
	if err := authz.Require(ctx, s.authz, authz.Subject{TenantID: tc.TenantID, UserID: tc.UserID}, p,
		authz.Device(resp.Rule.DeviceID)); err != nil {
		return tenantctx.Context{}, monitoringport.ThresholdRule{}, err
	}
	return tc, resp.Rule, nil
}

// filterID — идентификатор из параметра-фильтра перечня; false — не
// идентификатор (объектов с ним нет, перечень пуст).
func filterID(s string) (uuid.UUID, bool) {
	id, err := uuid.Parse(strings.TrimSpace(s))
	return id, err == nil
}

// ruleUpdate — новые значения и маска изменяемых полей из тела
// ThresholdRuleUpdate. Пустое тело — 422 (minProperties: 1); значения
// перечислений и границы — по схеме контракта (генератор их не
// проверяет).
func ruleUpdate(b api.ThresholdRuleUpdate) (monitoringport.ThresholdRule, []string, error) {
	var (
		src  monitoringport.ThresholdRule
		mask []string
		vs   []apperr.Violation
		err  error
	)
	if b.Operator != nil {
		mask = append(mask, monitoringport.FieldOperator)
		if src.Operator, err = enumOf(ruleOperator, string(*b.Operator), "/operator"); err != nil {
			vs = append(vs, violationOf(err))
		}
	}
	if b.Value != nil {
		mask = append(mask, monitoringport.FieldValue)
		src.Value = *b.Value
	}
	if b.HysteresisValue != nil {
		mask = append(mask, monitoringport.FieldHysteresisValue)
		if !isNull(b.HysteresisValue) {
			var h float64
			if err := json.Unmarshal(b.HysteresisValue, &h); err != nil {
				return src, nil, apperr.Wrap(apperr.BadRequest, errBadField)
			}
			src.HysteresisValue = &h
		}
	}
	if b.ForDurationSec != nil {
		mask = append(mask, monitoringport.FieldForDurationSec)
		src.ForDurationSec = monitoringport.DefaultForDurationSec
		if !isNull(b.ForDurationSec) {
			n, err := integer(b.ForDurationSec)
			if err != nil {
				return src, nil, err
			}
			if src.ForDurationSec, err = forDurationSec(n); err != nil {
				vs = append(vs, violationOf(err))
			}
		}
	}
	if b.RepeatIntervalSec != nil {
		mask = append(mask, monitoringport.FieldRepeatIntervalSec)
		src.RepeatIntervalSec = monitoringport.DefaultRepeatIntervalSec
		if !isNull(b.RepeatIntervalSec) {
			n, err := integer(b.RepeatIntervalSec)
			if err != nil {
				return src, nil, err
			}
			if src.RepeatIntervalSec, err = repeatIntervalSec(n); err != nil {
				vs = append(vs, violationOf(err))
			}
		}
	}
	if b.Severity != nil {
		mask = append(mask, monitoringport.FieldSeverity)
		if src.Severity, err = enumOf(ruleSeverity, string(*b.Severity), "/severity"); err != nil {
			vs = append(vs, violationOf(err))
		}
	}
	if b.Enabled != nil {
		mask = append(mask, monitoringport.FieldEnabled)
		src.Enabled = *b.Enabled
	}
	if len(mask) == 0 {
		vs = append(vs, apperr.Violation{Pointer: "/", Detail: "не указано ни одного изменяемого поля", Code: "required"})
	}
	if len(vs) > 0 {
		return src, nil, apperr.InvalidInput(vs...)
	}
	return src, mask, nil
}

// isNull — значение JSON — null.
func isNull(raw json.RawMessage) bool { return string(raw) == "null" }

// integer — число JSON для поля integer схемы; не число — 400.
// Целость проверяют forDurationSec и repeatIntervalSec: 400.0 — целое
// по JSON Schema, а Go в int64 его не читает.
func integer(raw json.RawMessage) (float64, error) {
	var n float64
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, apperr.Wrap(apperr.BadRequest, errBadField)
	}
	return n, nil
}

// fieldError — нарушение схемы значения поля тела правила.
type fieldError struct{ v apperr.Violation }

func (e fieldError) Error() string { return e.v.Pointer + ": " + e.v.Detail }

func violationOf(err error) apperr.Violation {
	var fe fieldError
	if errors.As(err, &fe) {
		return fe.v
	}
	return apperr.Violation{Pointer: "/", Detail: err.Error()}
}

// forDurationSec — выдержка: целое 0…86400 (схема ThresholdRuleCommon).
func forDurationSec(n float64) (int32, error) {
	if n != math.Trunc(n) || n < 0 || n > 86400 {
		return 0, fieldError{apperr.Violation{Pointer: "/forDurationSec", Detail: "целое от 0 до 86400 секунд", Code: "out-of-range"}}
	}
	return int32(n), nil
}

// repeatIntervalSec — период напоминания: целое не меньше 0 в пределах
// int32 (схема; нижнюю границу 300 для ненулевого периода проверяет
// модуль — инвариант правила).
func repeatIntervalSec(n float64) (int32, error) {
	if n != math.Trunc(n) || n < 0 || n > math.MaxInt32 {
		return 0, fieldError{apperr.Violation{Pointer: "/repeatIntervalSec", Detail: "целое не меньше 0 секунд", Code: "out-of-range"}}
	}
	return int32(n), nil
}

// enumOf — значение перечисления порта по значению контракта; неизвестное
// — нарушение поля pointer.
func enumOf[T ~string](values map[T]string, v, pointer string) (T, error) {
	for k, s := range values {
		if s == v {
			return k, nil
		}
	}
	return "", fieldError{apperr.Violation{Pointer: pointer, Detail: "недопустимое значение", Code: "invalid-enum"}}
}

// Значения перечислений правила в контракте REST.
var (
	ruleMetric = map[monitoringport.Metric]string{
		monitoringport.RuleMetricCO2PPM:       "co2Ppm",
		monitoringport.RuleMetricTemperatureC: "temperatureC",
		monitoringport.RuleMetricHumidityPct:  "humidityPct",
		monitoringport.RuleMetricAQI:          "aqi",
	}
	ruleOperator = map[monitoringport.Operator]string{
		monitoringport.OperatorGT: "gt", monitoringport.OperatorGTE: "gte",
		monitoringport.OperatorLT: "lt", monitoringport.OperatorLTE: "lte",
	}
	ruleSeverity = map[monitoringport.Severity]string{
		monitoringport.RuleSeverityInfo:     "info",
		monitoringport.RuleSeverityWarning:  "warning",
		monitoringport.RuleSeverityCritical: "critical",
	}
)

// thresholdRule — правило в типах контракта: поля уровня — вариант
// DeviceScopedRule, общие — ThresholdRule. effectiveSiteId правила
// устройства — текущая площадка устройства (R1.3.7); нераспределённое —
// null.
func thresholdRule(r monitoringport.ThresholdRule) (api.ThresholdRule, error) {
	forDuration, repeat := float64(r.ForDurationSec), float64(r.RepeatIntervalSec)
	severity := api.DeviceScopedRuleSeverity(ruleSeverity[r.Severity])
	updated := r.UpdatedAt
	out := api.ThresholdRule{Id: r.RuleID, Enabled: r.Enabled, CreatedAt: r.CreatedAt, UpdatedAt: &updated}
	if r.EffectiveSiteID != uuid.Nil {
		site := r.EffectiveSiteID
		out.EffectiveSiteId = &site
	}
	if err := out.FromDeviceScopedRule(api.DeviceScopedRule{
		Scope: api.DeviceScopedRuleScopeDevice, DeviceId: r.DeviceID,
		Metric:          api.DeviceScopedRuleMetric(ruleMetric[r.Metric]),
		Operator:        api.DeviceScopedRuleOperator(ruleOperator[r.Operator]),
		Value:           r.Value,
		HysteresisValue: r.HysteresisValue,
		ForDurationSec:  &forDuration, RepeatIntervalSec: &repeat, Severity: &severity,
	}); err != nil {
		return api.ThresholdRule{}, err
	}
	return out, nil
}
