package rules

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"alveola/internal/monitoring/domain"
)

// Жёстко заданное правило: CO₂ > 1000 ppm, срабатывание по первому
// показанию; идентификатор детерминирован парой «организация,
// устройство».
func TestSkeletonRule(t *testing.T) {
	t.Parallel()
	tenant, device := uuid.New(), uuid.New()
	r := SkeletonRule(tenant, device)
	assert.Equal(t, r.ID, SkeletonRule(tenant, device).ID, "повтор события — то же правило")
	assert.NotEqual(t, r.ID, SkeletonRule(uuid.New(), device).ID, "другая организация — другое правило")
	assert.Equal(t, domain.Rule{
		ID: r.ID, TenantID: tenant, Scope: domain.ScopeDevice, DeviceID: device,
		Metric: domain.MetricCO2PPM, Operator: domain.OperatorGT, Value: 1000,
		RepeatInterval: 900 * time.Second, Severity: domain.SeverityWarning, Enabled: true,
	}, r)
	assert.InDelta(t, 950, r.HysteresisOrDefault(), 1e-9)
}
