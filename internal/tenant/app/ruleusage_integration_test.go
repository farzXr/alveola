//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/platform/msgbus"
	tenantbus "alveola/internal/tenant/adapter/bus"
	"alveola/internal/tenant/adapter/repo"
	"alveola/internal/tenant/app/ruleusage"
)

// Проекция правил (R2.5.4): занятое правилами в отчёте об использовании —
// из событий rules.changed. Повтор, опоздавшее создание после удаления и
// удаление до создания дают тот же итог; удаление необратимо; событие
// организации, которой нет, отбрасывается без строки; соседняя
// организация проекцию не видит.
func TestRuleUsage_ProjectionFromEvents(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := register(t, e, uuid.New())
	b := register(t, e, uuid.New())
	p := ruleusage.New(e.pool, repo.RuleUsageRepo{})
	sub := tenantbus.NewRules(p)
	at := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	send := func(tenant, rule uuid.UUID, device *uuid.UUID, change string, when time.Time) {
		t.Helper()
		ev := monitoringport.RulesChanged{RuleID: rule, TenantID: tenant, Change: change, DeviceID: device,
			Enabled: true, ChangedAt: msgbus.At(when)}
		require.NoError(t, sub.Handle(ctx, msgbus.Event{Topic: monitoringport.TopicRulesChanged,
			Type: monitoringport.EventTypeRulesChanged, TenantID: tenant, Payload: mustJSON(t, ev)}))
	}
	d1, d2 := uuid.New(), uuid.New()
	r1, r2, r3, r4 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	send(a.TenantID, r1, &d1, monitoringport.RuleCreated, at)
	send(a.TenantID, r1, &d1, monitoringport.RuleCreated, at) // повтор доставки
	send(a.TenantID, r2, &d1, monitoringport.RuleCreated, at)
	send(a.TenantID, r3, &d2, monitoringport.RuleCreated, at)
	send(a.TenantID, r2, &d1, monitoringport.RuleUpdated, at.Add(time.Minute))
	send(a.TenantID, r3, nil, monitoringport.RuleDeleted, at.Add(2*time.Minute))
	send(a.TenantID, r3, &d2, monitoringport.RuleCreated, at) // опоздавшее создание
	send(a.TenantID, r4, nil, monitoringport.RuleDeleted, at.Add(time.Minute))
	send(a.TenantID, r4, &d2, monitoringport.RuleCreated, at) // удаление пришло раньше создания
	send(b.TenantID, uuid.New(), &d2, monitoringport.RuleCreated, at)
	send(uuid.New(), uuid.New(), &d2, monitoringport.RuleCreated, at) // организации нет

	got, err := p.CountRules(ctx, monitoringport.CountRulesRequest{TenantID: a.TenantID})
	require.NoError(t, err)
	assert.Equal(t, monitoringport.CountRulesResponse{TotalRuleCount: 2, MaxRulesOnSingleDevice: 2}, got)
	gotB, err := p.CountRules(ctx, monitoringport.CountRulesRequest{TenantID: b.TenantID})
	require.NoError(t, err)
	assert.Equal(t, monitoringport.CountRulesResponse{TotalRuleCount: 1, MaxRulesOnSingleDevice: 1}, gotB)

	admin, err := pgx.Connect(ctx, e.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, admin.Close(context.Background())) }()
	var rows int
	require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM tenants.rule_usage`).Scan(&rows))
	assert.Equal(t, 5, rows, "строки организации, которой нет, не появилось")

	err = sub.Handle(ctx, msgbus.Event{Topic: monitoringport.TopicRulesChanged, TenantID: a.TenantID,
		Payload: mustJSON(t, monitoringport.RulesChanged{RuleID: uuid.New(), TenantID: a.TenantID, Change: "ARCHIVED"})})
	var defect *msgbus.DefectError
	assert.ErrorAs(t, err, &defect, "неизвестный вид изменения — дефект сообщения")
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}
