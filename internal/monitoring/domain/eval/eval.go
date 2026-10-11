// Package eval — автомат оценки порогового правила (C4 L4
// 10c/07-threshold-evaluator.puml): чистая функция от состояния, правила,
// значения и момента — без базы и без часов, поэтому последовательности
// показаний проверяются исчерпывающе и без ожидания.
package eval

import (
	"time"

	"alveola/internal/monitoring/domain"
)

// Phase — фаза оценки правила на паре «правило × устройство»
// (rules.rule_eval_state.phase).
type Phase string

// Четыре фазы (10c/07, fourStatesRationale): Pending — нарушение началось,
// выдержка не истекла; Firing — тревога подтверждена; Recovering — начался
// возврат.
const (
	PhaseNormal     Phase = "NORMAL"
	PhasePending    Phase = "PENDING"
	PhaseFiring     Phase = "FIRING"
	PhaseRecovering Phase = "RECOVERING"
)

// State — фаза и момент её начала. Нулевое значение — NORMAL: отсутствие
// строки состояния и есть NORMAL (10c/08, resetOnManualClose).
type State struct {
	Phase   Phase
	SinceAt time.Time
}

// IsNormal сообщает, что состояние — NORMAL (в том числе нулевое).
func (s State) IsNormal() bool { return s.Phase == "" || s.Phase == PhaseNormal }

// Transition — значимый переход.
type Transition int

// Переходы.
const (
	// TransitionNone — фаза не изменилась или изменилась без последствий.
	TransitionNone Transition = iota
	// TransitionBreachConfirmed — нарушение подтверждено: создаётся
	// тревога. Выдаётся ровно на переходе в Firing.
	TransitionBreachConfirmed
	// TransitionRecoveryConfirmed — возврат подтверждён: тревога
	// закрывается (FR-22b; закрытие — R0.7.6).
	TransitionRecoveryConfirmed
)

// Observe применяет значение v правила rule в момент at к состоянию st и
// возвращает новое состояние и переход.
//
// Порог проверяется только в фазах Normal и Pending, гистерезис — только
// в Firing и Recovering: значение между порогом и гистерезисом в фазе
// Firing не является ни нарушением, ни возвратом (10c/07, recoveryLogic).
// Нулевая выдержка — отдельная ветвь: тревога на ПЕРВОМ показании, а не
// на втором (NFR-PERF-1).
func Observe(st State, rule domain.Rule, v float64, at time.Time) (State, Transition) {
	switch {
	case st.IsNormal():
		if !rule.Breach(v) {
			return State{Phase: PhaseNormal}, TransitionNone
		}
		if rule.ForDuration == 0 {
			return State{Phase: PhaseFiring, SinceAt: at}, TransitionBreachConfirmed
		}
		return State{Phase: PhasePending, SinceAt: at}, TransitionNone

	case st.Phase == PhasePending:
		if !rule.Breach(v) {
			// Сброс отсчёта полный: «10 минут с перерывами» — не «10 минут
			// подряд».
			return State{Phase: PhaseNormal}, TransitionNone
		}
		if at.Sub(st.SinceAt) >= rule.ForDuration {
			return State{Phase: PhaseFiring, SinceAt: at}, TransitionBreachConfirmed
		}
		return st, TransitionNone

	case st.Phase == PhaseFiring:
		if !rule.Recovered(v) {
			return st, TransitionNone
		}
		// Возврат подтверждается со следующего показания и при нулевой
		// выдержке: особая ветвь в 10c/07 задана только для нарушения.
		return State{Phase: PhaseRecovering, SinceAt: at}, TransitionNone

	case st.Phase == PhaseRecovering:
		if !rule.Recovered(v) {
			// Возврат отменён: тревога продолжается с прежней отметкой.
			return State{Phase: PhaseFiring, SinceAt: st.SinceAt}, TransitionNone
		}
		if at.Sub(st.SinceAt) >= rule.ForDuration {
			return State{Phase: PhaseNormal}, TransitionRecoveryConfirmed
		}
		return st, TransitionNone

	default:
		// Неизвестная фаза в хранилище — начать с нормы, а не застрять.
		return Observe(State{}, rule, v, at)
	}
}
