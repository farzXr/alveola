package grpcclient_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "alveola/gen/alveola/monitoringrules/v1"
	"alveola/internal/monitoring/adapter/grpcclient"
	"alveola/internal/monitoring/adapter/grpcin"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

// rules — порт правил и тревог, запоминающий запрос.
type rules struct {
	port.MonitoringRules

	asked any
	rule  port.ThresholdRule
	alert port.Alert
	err   error
}

func (f *rules) CreateRule(_ context.Context, r port.CreateRuleRequest) (port.CreateRuleResponse, error) {
	f.asked = r
	return port.CreateRuleResponse{Rule: f.rule}, f.err
}

func (f *rules) UpdateRule(_ context.Context, r port.UpdateRuleRequest) (port.UpdateRuleResponse, error) {
	f.asked = r
	return port.UpdateRuleResponse{Rule: f.rule}, f.err
}

func (f *rules) GetRule(_ context.Context, r port.GetRuleRequest) (port.GetRuleResponse, error) {
	f.asked = r
	return port.GetRuleResponse{Rule: f.rule}, f.err
}

func (f *rules) ListRules(_ context.Context, r port.ListRulesRequest) (port.ListRulesResponse, error) {
	f.asked = r
	return port.ListRulesResponse{Rules: []port.ThresholdRule{f.rule}, Page: port.PageResponse{NextCursor: "n"}}, f.err
}

func (f *rules) DeleteRule(_ context.Context, r port.DeleteRuleRequest) (port.DeleteRuleResponse, error) {
	f.asked = r
	return port.DeleteRuleResponse{Deleted: true}, f.err
}

func (f *rules) CountRules(_ context.Context, r port.CountRulesRequest) (port.CountRulesResponse, error) {
	f.asked = r
	return port.CountRulesResponse{TotalRuleCount: 12, MaxRulesOnSingleDevice: 5}, f.err
}

func (f *rules) GetAlert(_ context.Context, r port.GetAlertRequest) (port.GetAlertResponse, error) {
	f.asked = r
	return port.GetAlertResponse{Alert: f.alert}, f.err
}

func (f *rules) AcknowledgeAlert(_ context.Context, r port.AcknowledgeAlertRequest) (port.AcknowledgeAlertResponse, error) {
	f.asked = r
	return port.AcknowledgeAlertResponse{Alert: f.alert}, f.err
}

func (f *rules) ResolveAlert(_ context.Context, r port.ResolveAlertRequest) (port.ResolveAlertResponse, error) {
	f.asked = r
	return port.ResolveAlertResponse{Alert: f.alert}, f.err
}

func (f *rules) PurgeTenantData(_ context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	f.asked = r
	return port.PurgeTenantDataResponse{DeletedRules: 3, DeletedAlerts: 9}, f.err
}

func dialRules(t *testing.T, f *rules) *grpcclient.Client {
	t.Helper()
	cfg := config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}
	s := grpcx.NewServer(cfg, slog.New(slog.DiscardHandler))
	grpcin.New(f).Register(s.Registrar())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	c, closeConn, err := grpcclient.Dial(s.Addr(), cfg)
	require.NoError(t, err)
	t.Cleanup(closeConn)
	return c
}

// Методы правил и тревог проходят через контракт без потерь: запрос
// доходит до порта сервера, ответ — до Gateway (R2.5.4).
func TestRoundTrip_Rules(t *testing.T) {
	t.Parallel()
	tenant, device, user := uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 11, 8, 10, 0, 0, 0, time.UTC)
	hyst := 0.0
	f := &rules{
		rule: port.ThresholdRule{RuleID: uuid.New(), TenantID: tenant, DeviceID: device, Metric: port.RuleMetricHumidityPct,
			Operator: port.OperatorLTE, Value: 30, Scope: port.RuleScopeDevice, EffectiveSiteID: uuid.New(),
			HysteresisValue: &hyst, ForDurationSec: 0, RepeatIntervalSec: 900, Severity: port.RuleSeverityWarning,
			Enabled: true, CreatedAt: at, UpdatedAt: at.Add(time.Minute), ETag: `W/"3"`},
		alert: port.Alert{ID: uuid.New(), TenantID: tenant, DeviceID: device, RuleID: uuid.New(),
			Kind: port.KindThresholdBreach, State: port.AlertStateAcknowledged, Severity: port.RuleSeverityCritical,
			Metric: port.RuleMetricCO2PPM, Value: 1500, Threshold: 1000, DedupKey: "d", Seq: 2, TriggeredAt: at,
			AcknowledgedAt: at.Add(time.Minute), AcknowledgedBy: user},
	}
	c := dialRules(t, f)
	ctx := t.Context()

	zero, repeat := int32(0), int32(600)
	create := port.CreateRuleRequest{TenantID: tenant, Scope: port.RuleScopeSite, SiteID: uuid.New(),
		Metric: port.RuleMetricTemperatureC, Operator: port.OperatorGT, Value: 28.5, HysteresisValue: &hyst,
		ForDurationSec: &zero, RepeatIntervalSec: &repeat, Severity: port.RuleSeverityInfo, CreatedByUserID: user}
	cr, err := c.CreateRule(ctx, create)
	require.NoError(t, err)
	assert.Equal(t, create, f.asked, "ноль в полях подавления шума — значение, а не «не задано»")
	assert.Equal(t, f.rule, cr.Rule)

	update := port.UpdateRuleRequest{RuleID: f.rule.RuleID, TenantID: tenant, Rule: f.rule,
		UpdateMask: []string{port.FieldValue, port.FieldEnabled}, IfMatch: `W/"3"`, ChangedByUserID: user}
	ur, err := c.UpdateRule(ctx, update)
	require.NoError(t, err)
	assert.Equal(t, update, f.asked)
	assert.Equal(t, f.rule, ur.Rule)

	gr, err := c.GetRule(ctx, port.GetRuleRequest{RuleID: f.rule.RuleID, TenantID: tenant})
	require.NoError(t, err)
	assert.Equal(t, f.rule, gr.Rule)

	list := port.ListRulesRequest{TenantID: tenant, SiteIDs: []uuid.UUID{uuid.New()}, IncludeUnassigned: true,
		Page: port.PageRequest{Cursor: "c", Limit: 20}}
	lr, err := c.ListRules(ctx, list)
	require.NoError(t, err)
	assert.Equal(t, list, f.asked)
	assert.Equal(t, []port.ThresholdRule{f.rule}, lr.Rules)
	assert.Equal(t, "n", lr.Page.NextCursor)

	del := port.DeleteRuleRequest{RuleID: f.rule.RuleID, TenantID: tenant, DeletedByUserID: user}
	dr, err := c.DeleteRule(ctx, del)
	require.NoError(t, err)
	assert.Equal(t, del, f.asked)
	assert.True(t, dr.Deleted)

	cnt, err := c.CountRules(ctx, port.CountRulesRequest{TenantID: tenant})
	require.NoError(t, err)
	assert.Equal(t, port.CountRulesResponse{TotalRuleCount: 12, MaxRulesOnSingleDevice: 5}, cnt)

	ga, err := c.GetAlert(ctx, port.GetAlertRequest{AlertID: f.alert.ID, TenantID: tenant})
	require.NoError(t, err)
	assert.Equal(t, f.alert, ga.Alert)

	ack := port.AcknowledgeAlertRequest{AlertID: f.alert.ID, TenantID: tenant, AcknowledgedByUserID: user}
	_, err = c.AcknowledgeAlert(ctx, ack)
	require.NoError(t, err)
	assert.Equal(t, ack, f.asked)

	res := port.ResolveAlertRequest{AlertID: f.alert.ID, TenantID: tenant, ResolvedByUserID: user, Comment: "проветрили"}
	_, err = c.ResolveAlert(ctx, res)
	require.NoError(t, err)
	assert.Equal(t, res, f.asked)

	purge := port.PurgeTenantDataRequest{TenantID: tenant, DataRequestID: uuid.New()}
	pr, err := c.PurgeTenantData(ctx, purge)
	require.NoError(t, err)
	assert.Equal(t, purge, f.asked)
	assert.Equal(t, port.PurgeTenantDataResponse{DeletedRules: 3, DeletedAlerts: 9}, pr)
}

// Отказ проверки и рассогласование версии доходят до Gateway тем же видом
// (код HTTP Gateway выбирает по виду ошибки).
func TestRoundTrip_RuleErrors(t *testing.T) {
	t.Parallel()
	for _, kind := range []apperr.Kind{apperr.PreconditionFailed, apperr.NotFound} {
		c := dialRules(t, &rules{err: apperr.New(kind, "отказ")})
		_, err := c.UpdateRule(t.Context(), port.UpdateRuleRequest{RuleID: uuid.New(), TenantID: uuid.New()})
		require.Error(t, err)
		assert.Equal(t, kind, apperr.KindOf(err))
	}
}

func TestEnums_RuleContract(t *testing.T) {
	t.Parallel()
	for num, name := range v1.RuleScope_name {
		if num != 0 {
			assert.Equal(t, v1.RuleScope(num), grpcin.Scopes.Wire(grpcin.Scopes.Port(v1.RuleScope(num))), name)
		}
	}
	for _, op := range []port.Operator{port.OperatorGT, port.OperatorGTE, port.OperatorLT, port.OperatorLTE} {
		assert.Equal(t, op, grpcin.Operators.Port(grpcin.Operators.Wire(op)))
	}
}
