package eval

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"alveola/internal/monitoring/domain"
)

var t0 = time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)

// step — показание и ожидаемый результат автомата.
type step struct {
	at    time.Duration // от t0
	v     float64
	phase Phase
	tr    Transition
}

func run(t *testing.T, rule domain.Rule, steps []step) {
	t.Helper()
	var st State
	for i, s := range steps {
		var tr Transition
		st, tr = Observe(st, rule, s.v, t0.Add(s.at))
		assert.Equal(t, s.phase, st.Phase, "шаг %d (%v): фаза", i, s.v)
		assert.Equal(t, s.tr, tr, "шаг %d (%v): переход", i, s.v)
	}
}

func co2(forDuration time.Duration) domain.Rule {
	return domain.Rule{Metric: domain.MetricCO2PPM, Operator: domain.OperatorGT, Value: 1000, ForDuration: forDuration, Enabled: true}
}

// Нулевая выдержка — тревога на ПЕРВОМ показании (10c/07, дефект 4); на
// следующих показаниях выше порога — без повторного срабатывания
// (дефект 3).
func TestObserve_ZeroDurationFiresOnFirstReading(t *testing.T) {
	t.Parallel()
	run(t, co2(0), []step{
		{0, 900, PhaseNormal, TransitionNone},
		{30 * time.Second, 1200, PhaseFiring, TransitionBreachConfirmed},
		{60 * time.Second, 1300, PhaseFiring, TransitionNone},
		{90 * time.Second, 1100, PhaseFiring, TransitionNone},
	})
}

// Выдержка: нарушение подтверждается после непрерывного удержания;
// перерыв сбрасывает отсчёт полностью.
func TestObserve_ForDuration(t *testing.T) {
	t.Parallel()
	run(t, co2(time.Minute), []step{
		{0, 1200, PhasePending, TransitionNone},
		{30 * time.Second, 1200, PhasePending, TransitionNone},
		{45 * time.Second, 900, PhaseNormal, TransitionNone}, // сброс
		{60 * time.Second, 1200, PhasePending, TransitionNone},
		{100 * time.Second, 1200, PhasePending, TransitionNone},
		{120 * time.Second, 1200, PhaseFiring, TransitionBreachConfirmed}, // 60 с подряд
	})
}

// Значение между порогом и гистерезисом в фазе Firing не закрывает
// тревогу (TC-FR22b-01); возврат требует удержания; срыв возврата —
// обратно в Firing.
func TestObserve_HysteresisAndRecovery(t *testing.T) {
	t.Parallel()
	run(t, co2(time.Minute), []step{
		{0, 1200, PhasePending, TransitionNone},
		{60 * time.Second, 1200, PhaseFiring, TransitionBreachConfirmed},
		{90 * time.Second, 970, PhaseFiring, TransitionNone}, // ниже порога, выше гистерезиса 950
		{120 * time.Second, 940, PhaseRecovering, TransitionNone},
		{150 * time.Second, 990, PhaseFiring, TransitionNone}, // возврат отменён
		{180 * time.Second, 900, PhaseRecovering, TransitionNone},
		{240 * time.Second, 900, PhaseNormal, TransitionRecoveryConfirmed},
	})
}

// Неизвестная фаза из хранилища — начало с нормы.
func TestObserve_UnknownPhaseStartsOver(t *testing.T) {
	t.Parallel()
	st, tr := Observe(State{Phase: "BROKEN", SinceAt: t0}, co2(0), 1200, t0)
	assert.Equal(t, PhaseFiring, st.Phase)
	assert.Equal(t, TransitionBreachConfirmed, tr)
}
