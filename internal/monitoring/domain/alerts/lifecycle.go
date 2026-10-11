package alerts

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Жизненный цикл тревоги (C4 L4 10c/00-alert-lifecycle.puml; FR-22a):
// FIRING → (ACKNOWLEDGED) → RESOLVED. Переходы — методы агрегата Alert
// (00-domain-model.puml: Acknowledge, Resolve), а не присваивание поля
// State: недопустимый переход — ошибка, и проверить таблицу переходов
// можно исчерпывающе, без базы.
//
// Два перехода, которых НЕТ (10c/00, примечания):
//   - ACKNOWLEDGED → FIRING: продолжающееся нарушение не «воскрешает»
//     подтверждённую тревогу — иначе подтверждение не прекращало бы
//     напоминания (FR-29);
//   - RESOLVED → что-либо: закрытая тревога терминальна; новое нарушение
//     — новая тревога с новым идентификатором (ключ подавления освобождён
//     частичным индексом).

// Ошибки переходов.
var (
	// ErrAlreadyAcknowledged — тревога уже подтверждена: повтор
	// подтверждения — не ошибка для вызывающего, а признак
	// идемпотентности (состояние не меняется, событие не публикуется).
	ErrAlreadyAcknowledged = errors.New("monitoring: тревога уже подтверждена")
	// ErrAlreadyResolved — тревога закрыта: подтверждать и закрывать
	// нечего.
	ErrAlreadyResolved = errors.New("monitoring: тревога уже закрыта")
	// ErrNotFiring — напоминание возможно только по неподтверждённой
	// открытой тревоге (FIRING): подтверждение прекращает напоминания
	// (FR-29), закрытие — тоже.
	ErrNotFiring = errors.New("monitoring: тревога не в состоянии FIRING")
)

// IsOpen сообщает, что тревога открыта (FIRING или ACKNOWLEDGED) — ровно
// те состояния, что в условии частичного индекса alerts_open_dedup_key.
func (a Alert) IsOpen() bool { return a.State == StateFiring || a.State == StateAcknowledged }

// Acknowledge подтверждает тревогу пользователем by в момент at (FR-29):
// FIRING → ACKNOWLEDGED. Подтверждённая — ErrAlreadyAcknowledged, закрытая
// — ErrAlreadyResolved; состояние в обоих случаях не меняется.
func (a *Alert) Acknowledge(by uuid.UUID, at time.Time) error {
	switch a.State {
	case StateFiring:
		a.State, a.AcknowledgedBy, a.AcknowledgedAt = StateAcknowledged, by, at.UTC()
		return nil
	case StateAcknowledged:
		return ErrAlreadyAcknowledged
	case StateResolved:
		return ErrAlreadyResolved
	default:
		// Неизвестное состояние из хранилища — не открыта: подтверждать
		// нечего.
		return ErrAlreadyResolved
	}
}

// Resolve закрывает открытую тревогу с основанием r в момент at:
// FIRING или ACKNOWLEDGED → RESOLVED. Закрытая — ErrAlreadyResolved.
func (a *Alert) Resolve(r Resolution, at time.Time) error {
	if !a.IsOpen() {
		return ErrAlreadyResolved
	}
	a.State, a.Resolution, a.ResolvedAt = StateResolved, r, at.UTC()
	return nil
}

// RegisterRepeat отмечает очередное напоминание (00-domain-model.puml,
// Alert.RegisterRepeat; решение Р-3): номер повтора увеличивается на 1.
// Только из FIRING — иначе ErrNotFiring, и номер не меняется.
func (a *Alert) RegisterRepeat() error {
	if a.State != StateFiring {
		return ErrNotFiring
	}
	a.RepeatIndex++
	return nil
}

// Action — решение о новом подтверждённом нарушении (10c/10-deduplicator,
// Action). Значения «пропустить» нет: его не возвращала бы ни одна ветвь.
type Action int

// Решения.
const (
	// ActionCreate — создать тревогу с новым идентификатором и
	// оповестить.
	ActionCreate Action = iota + 1
	// ActionUpdateSilently — открытая тревога по этому ключу уже есть:
	// новая не создаётся, оповещения нет (FR-22a).
	ActionUpdateSilently
)

// Decide — решение о подтверждённом нарушении при открытой тревоге
// existing по тому же ключу подавления (nil — открытой нет; 10c/10,
// decisionTable): нет открытой (в том числе последняя закрыта) — новая
// тревога; FIRING или ACKNOWLEDGED — молчаливое обновление (у
// подтверждённой напоминания уже отменены). Чистая функция: поиск
// открытой тревоги выполняет прикладной слой.
func Decide(existing *Alert) Action {
	if existing == nil || !existing.IsOpen() {
		return ActionCreate
	}
	return ActionUpdateSilently
}

// ActorType — кто выполнил переход (AlertStateChanged.actor_type;
// alveola.common.v1.ActorType без префикса).
type ActorType string

// Типы актора.
const (
	ActorSystem           ActorType = "SYSTEM"
	ActorUser             ActorType = "USER"
	ActorPlatformOperator ActorType = "PLATFORM_OPERATOR"
)

// Actor — актор перехода: тип и идентификатор (uuid.Nil у SYSTEM —
// переход выполнила автоматика).
type Actor struct {
	Type ActorType
	ID   uuid.UUID
}

// System — актор автоматического перехода.
var System = Actor{Type: ActorSystem}
