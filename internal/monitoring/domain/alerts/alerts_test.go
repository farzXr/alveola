package alerts

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"alveola/internal/monitoring/domain"
)

// Формат ключа подавления зафиксирован контрактом:
// tenant_id:device_id:rule_id:kind, rule_id пуст у тревоги без правила.
func TestDedupKey(t *testing.T) {
	t.Parallel()
	tenant, device, rule := uuid.New(), uuid.New(), uuid.New()
	assert.Equal(t, tenant.String()+":"+device.String()+":"+rule.String()+":THRESHOLD_BREACH",
		DedupKey(tenant, device, rule, KindThresholdBreach))
	assert.Equal(t, tenant.String()+":"+device.String()+"::DEVICE_OFFLINE",
		DedupKey(tenant, device, uuid.Nil, KindDeviceOffline))
}

// Тревога сохраняет снимки метрики, порога и площадки на момент
// срабатывания.
func TestNewThresholdAlert(t *testing.T) {
	t.Parallel()
	rule := domain.Rule{ID: uuid.New(), TenantID: uuid.New(), Metric: domain.MetricCO2PPM,
		Operator: domain.OperatorGT, Value: 1000, Severity: domain.SeverityWarning}
	id, device, site := uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	a := NewThresholdAlert(id, rule, device, site, 1234.5, 7, at)
	assert.Equal(t, Alert{
		ID: id, TenantID: rule.TenantID, DeviceID: device, SiteID: site, RuleID: rule.ID,
		Kind: KindThresholdBreach, State: StateFiring,
		DedupKey: DedupKey(rule.TenantID, device, rule.ID, KindThresholdBreach),
		Severity: domain.SeverityWarning, Metric: domain.MetricCO2PPM, Value: 1234.5, Threshold: 1000,
		Seq: 7, TriggeredAt: at.UTC(),
	}, a)
}

// Идентификатор тревоги — UUIDv7 (упорядочен по времени: журнал «новые
// первыми» — по убыванию идентификатора), каждый раз новый.
func TestNewID(t *testing.T) {
	t.Parallel()
	a, err := NewID()
	assert.NoError(t, err)
	b, err := NewID()
	assert.NoError(t, err)
	assert.Equal(t, uuid.Version(7), a.Version())
	assert.NotEqual(t, a, b)
}

// Тревога о потере связи — без правила, метрики, значения и порога, с
// ключом подавления с пустым сегментом правила (одна открытая на
// устройство) и причиной (R1.2.5).
func TestNewOfflineAlert(t *testing.T) {
	t.Parallel()
	id, tenant, device, site := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 4, 12, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	assert.Equal(t, Alert{
		ID: id, TenantID: tenant, DeviceID: device, SiteID: site, Kind: KindDeviceOffline, State: StateFiring,
		DedupKey: tenant.String() + ":" + device.String() + "::DEVICE_OFFLINE", Severity: domain.SeverityWarning,
		Seq: 5, TriggeredAt: at.UTC(), OfflineReason: OfflineNotReturned,
	}, NewOfflineAlert(id, tenant, device, site, 5, at, OfflineNotReturned))
}
