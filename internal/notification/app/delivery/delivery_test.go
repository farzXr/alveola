package delivery_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/jobs"
)

// 10d/06, twoQueuesRule; 10d/11, budgetRule: критическое — своя очередь,
// высший приоритет и три попытки (лестница 1 и 5 с укладывается в бюджет
// 16 с); остальное — очередь default, предупреждение раньше
// информационного, четыре попытки.
func TestPlacement(t *testing.T) {
	t.Parallel()
	for sev, want := range map[domain.Severity]jobs.InsertOpts{
		domain.SeverityCritical: {Queue: jobs.QueueCritical, Priority: 1, MaxAttempts: 3},
		domain.SeverityWarning:  {Queue: jobs.QueueDefault, Priority: 2, MaxAttempts: 4},
		domain.SeverityInfo:     {Queue: jobs.QueueDefault, Priority: 3, MaxAttempts: 4},
		"FUTURE":                {Queue: jobs.QueueDefault, Priority: 3, MaxAttempts: 4},
	} {
		assert.Equal(t, want, delivery.Placement(sev), sev)
	}
}

// 10d/11, Policy: пауза — ступень лестницы по номеру неудавшейся попытки
// (1 → 1 с, 2 → 5 с, 3 и дальше → 15 с) плюс разброс до 20 % ступени.
func TestRetryDelay(t *testing.T) {
	t.Parallel()
	l := delivery.RetryLadder
	assert.Equal(t, []time.Duration{time.Second, 5 * time.Second, 15 * time.Second}, l)
	assert.Equal(t, time.Second, delivery.RetryDelay(1, l, 0))
	assert.Equal(t, 5*time.Second, delivery.RetryDelay(2, l, 0))
	assert.Equal(t, 15*time.Second, delivery.RetryDelay(3, l, 0))
	assert.Equal(t, 15*time.Second, delivery.RetryDelay(9, l, 0), "дальше последней ступени не растёт")
	assert.Equal(t, time.Second, delivery.RetryDelay(0, l, 0), "номер попытки не меньше 1")
	assert.Equal(t, 6*time.Second, delivery.RetryDelay(2, l, 1), "разброс — до 20 % ступени")
	assert.Equal(t, time.Duration(0), delivery.RetryDelay(1, nil, 0.5))
	for range 100 {
		d := delivery.RetryDelay(1, l, delivery.Jitter())
		assert.True(t, d >= time.Second && d < 1200*time.Millisecond, d)
	}
}

// Задание river: тип, снимок тревоги в аргументах туда и обратно (JSON
// таблицы river_job) без потерь; персональных данных в аргументах нет.
func TestArgs_RoundTrip(t *testing.T) {
	t.Parallel()
	a := domain.AlertRef{AlertID: uuid.New(), TenantID: uuid.New(), DeviceID: uuid.New(), SiteID: uuid.New(),
		Kind: domain.AlertKindThresholdBreach, Severity: domain.SeverityCritical, Metric: domain.MetricCO2PPM,
		Value: 1500, Threshold: 1000, TriggeredAt: time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC), RepeatIndex: 2}
	args := delivery.Args{DeliveryID: uuid.New(), TenantID: a.TenantID, AlertID: a.AlertID, Alert: delivery.SnapshotOf(a)}
	assert.Equal(t, "notification_delivery", args.Kind())
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	var back delivery.Args
	require.NoError(t, json.Unmarshal(raw, &back))
	assert.Equal(t, a, back.Ref())
	assert.Contains(t, string(raw), `"alert_id":"`+a.AlertID.String()+`"`, "ключ отмены — на верхнем уровне аргументов")
	assert.NotContains(t, string(raw), "offline_reason", "у тревоги по правилу причины нет")

	// R1.2.5: причина тревоги о потере связи переживает задание.
	off := domain.AlertRef{AlertID: uuid.New(), TenantID: uuid.New(), DeviceID: uuid.New(),
		Kind: domain.AlertKindDeviceOffline, Severity: domain.SeverityWarning, OfflineReason: domain.OfflineNotReturned,
		TriggeredAt: time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)}
	raw, err = json.Marshal(delivery.Args{DeliveryID: uuid.New(), TenantID: off.TenantID, AlertID: off.AlertID,
		Alert: delivery.SnapshotOf(off)})
	require.NoError(t, err)
	back = delivery.Args{}
	require.NoError(t, json.Unmarshal(raw, &back))
	assert.Equal(t, off, back.Ref())
}
