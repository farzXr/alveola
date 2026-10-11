package rules

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/monitoring/domain"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
)

// Маска применяет только перечисленные поля; nil в hysteresis_value —
// сброс к умолчанию; неизвестный путь — 422, а не молчаливый пропуск.
func TestApply(t *testing.T) {
	t.Parallel()
	h := 900.0
	r := domain.Rule{Operator: domain.OperatorGT, Value: 1000, Hysteresis: &h, ForDuration: time.Minute,
		RepeatInterval: 15 * time.Minute, Severity: domain.SeverityWarning, Enabled: true}

	got, err := apply(r, port.ThresholdRule{Value: 1200, Enabled: false}, []string{port.FieldValue})
	require.NoError(t, err)
	assert.InDelta(t, 1200, got.Value, 0)
	assert.True(t, got.Enabled, "enabled вне маски не меняется (иначе «изменить порог» выключило бы правило)")
	assert.Equal(t, &h, got.Hysteresis)

	got, err = apply(r, port.ThresholdRule{ForDurationSec: 0, RepeatIntervalSec: 600, Severity: domain.SeverityCritical},
		[]string{port.FieldHysteresisValue, port.FieldForDurationSec, port.FieldRepeatIntervalSec, port.FieldSeverity,
			port.FieldEnabled})
	require.NoError(t, err)
	assert.Nil(t, got.Hysteresis, "nil в маске — сброс к умолчанию")
	assert.Zero(t, got.ForDuration, "выдержка 0 — законное значение")
	assert.Equal(t, 10*time.Minute, got.RepeatInterval)
	assert.Equal(t, domain.SeverityCritical, got.Severity)
	assert.False(t, got.Enabled)

	_, err = apply(r, port.ThresholdRule{}, []string{"metric"})
	require.Error(t, err)
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err), "метрика правила не изменяется")
}

// Нарушения инвариантов — 422 с указателями на поля REST.
func TestInvalid(t *testing.T) {
	t.Parallel()
	h := 1100.0
	err := invalid(domain.Rule{Metric: domain.MetricCO2PPM, Operator: domain.OperatorGT, Value: 1000, Hysteresis: &h,
		Severity: domain.SeverityWarning, RepeatInterval: time.Minute})
	require.Error(t, err)
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err))
	var pointers []string
	for _, v := range apperr.ViolationsOf(err) {
		pointers = append(pointers, v.Pointer)
	}
	assert.ElementsMatch(t, []string{"/hysteresisValue", "/repeatIntervalSec"}, pointers)
	assert.NoError(t, invalid(domain.Rule{Metric: domain.MetricCO2PPM, Operator: domain.OperatorGT, Value: 1000,
		Severity: domain.SeverityWarning}))
}

// Отказ по квоте — 429 quota-exceeded с ресурсом rules, занятым и
// пределом устройства (FR-24, FR-11a).
func TestExceeded(t *testing.T) {
	t.Parallel()
	err := Exceeded(3, 3)
	assert.Equal(t, apperr.QuotaExceeded, apperr.KindOf(err))
	q, ok := apperr.QuotaOf(err)
	require.True(t, ok)
	assert.Equal(t, apperr.Quota{Resource: "rules", Current: 3, Limit: 3}, q)
	assert.Contains(t, apperr.DetailOf(err), "3 из 3")
}

// Ключ блокировки различает устройства и организации: работа с разными
// устройствами не выстраивается в очередь.
func TestQuotaLockKey(t *testing.T) {
	t.Parallel()
	tenant, device := uuid.New(), uuid.New()
	assert.Equal(t, QuotaLockKey(tenant, device), QuotaLockKey(tenant, device))
	assert.NotEqual(t, QuotaLockKey(tenant, device), QuotaLockKey(tenant, uuid.New()))
	assert.NotEqual(t, QuotaLockKey(tenant, device), QuotaLockKey(uuid.New(), device))
}

// Сообщение порта повторяет правило: секунды, копия гистерезиса и
// версия.
func TestToPort(t *testing.T) {
	t.Parallel()
	h := 950.0
	r := domain.Rule{ID: uuid.New(), TenantID: uuid.New(), Scope: domain.ScopeDevice, DeviceID: uuid.New(),
		Metric: domain.MetricCO2PPM, Operator: domain.OperatorGT, Value: 1000, Hysteresis: &h,
		ForDuration: time.Minute, RepeatInterval: 15 * time.Minute, Severity: domain.SeverityWarning, Enabled: true}
	p := ToPort(r)
	assert.Equal(t, int32(60), p.ForDurationSec)
	assert.Equal(t, int32(900), p.RepeatIntervalSec)
	assert.Equal(t, r.ETag(), p.ETag)
	require.NotNil(t, p.HysteresisValue)
	assert.InDelta(t, 950, *p.HysteresisValue, 0)
	h = 1
	assert.InDelta(t, 950, *p.HysteresisValue, 0, "копия, а не ссылка на поле правила")
}

// Размер страницы: 0 — по умолчанию, вне 1…200 — 422.
func TestPageLimit(t *testing.T) {
	t.Parallel()
	n, err := pageLimit(0)
	require.NoError(t, err)
	assert.Equal(t, port.DefaultPageLimit, n)
	_, err = pageLimit(port.MaxPageLimit + 1)
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err))
}
