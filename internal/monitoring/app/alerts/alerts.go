// Package alerts — оценка проверенного показания и жизненный цикл
// тревоги (C4 L4 10c, README «Путь показания»: Effective Rule Resolver →
// Threshold Evaluator ↔ Rule State Store → Alert Lifecycle Manager ↔
// Deduplicator → Alert Repository + Alert Outbox Writer).
//
// Все шаги — в ОДНОЙ транзакции с контекстом организации: состояние
// оценки, тревога и событие alerts.events фиксируются вместе или не
// фиксируются вовсе. Прямая публикация после фиксации была бы двойной
// записью: отказ между ними давал бы тревогу без оповещения.
//
// Объём: срабатывание с подавлением повтора (R0.3.5, R0.7.3), закрытие
// тревог удалённого правила (R0.7.3), напоминания (R0.7.4),
// подтверждение (R0.7.5), закрытие по подтверждённому возврату (R0.7.6),
// тревога о потере связи и закрытие тревог по возврату в сеть и отвязке
// устройства (R0.7.7), ручное закрытие со сбросом состояния оценки
// (R1.6.1).
package alerts

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/monitoring/domain"
	domainalerts "alveola/internal/monitoring/domain/alerts"
	"alveola/internal/monitoring/domain/eval"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
)

// Reading — проверенное показание (тело telemetry.validated без
// транспортных деталей).
type Reading struct {
	TenantID uuid.UUID
	DeviceID uuid.UUID
	SiteID   uuid.UUID // uuid.Nil — нераспределено
	// ObservedAt — опорное время (= received_at): по нему ведётся выдержка.
	ObservedAt time.Time
	Values     map[domain.Metric]float64
	// Buffered — показание из буфера устройства после потери связи
	// (BR-22): по устаревшему значению тревога не порождается.
	Buffered bool
}

// RuleSource — эффективный набор правил устройства (10c/03). Объём
// R0.3.5 — правила уровня устройства; правила площадки с приоритетом
// правила устройства по той же метрике (FR-21c) — с площадками (R1).
type RuleSource interface {
	DeviceRules(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) ([]domain.Rule, error)
	// RepeatInterval — период напоминания правила ruleID (текущий, а не
	// на момент срабатывания: изменение периода действует на следующее
	// напоминание); false — правила нет (удалено).
	RepeatInterval(ctx context.Context, tx pgx.Tx, ruleID uuid.UUID) (time.Duration, bool, error)
}

// StateStore — состояние оценки (10c/08). Отсутствие строки — NORMAL.
type StateStore interface {
	LoadBatch(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (map[uuid.UUID]eval.State, error)
	Save(ctx context.Context, tx pgx.Tx, ruleID, deviceID uuid.UUID, st eval.State, at time.Time) error
	Reset(ctx context.Context, tx pgx.Tx, ruleID, deviceID uuid.UUID) error
	// ResetDevice удаляет состояние оценки всех правил устройства.
	ResetDevice(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) error
}

// AlertRepository — тревоги (10c/12). Методы работают в транзакции
// вызывающего с контекстом организации.
type AlertRepository interface {
	// NextSeq — следующий номер события тревоги.
	NextSeq(ctx context.Context, tx pgx.Tx) (int64, error)
	// InsertOpen добавляет открытую тревогу; false — по её ключу
	// подавления уже есть открытая тревога (частичный уникальный индекс),
	// и новая не создана.
	InsertOpen(ctx context.Context, tx pgx.Tx, a domainalerts.Alert) (bool, error)
	// FindOpenByDedupKey — открытая тревога по ключу подавления; nil —
	// открытой нет.
	FindOpenByDedupKey(ctx context.Context, tx pgx.Tx, key string) (*domainalerts.Alert, error)
	// LockOpenByRule — открытые тревоги правила с блокировкой строк до
	// конца транзакции.
	LockOpenByRule(ctx context.Context, tx pgx.Tx, ruleID uuid.UUID) ([]domainalerts.Alert, error)
	// LockOpenByDevice — открытые тревоги устройства видов kinds (пусто —
	// всех видов) с блокировкой строк.
	LockOpenByDevice(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, kinds ...domainalerts.Kind) ([]domainalerts.Alert, error)
	// SaveLifecycle записывает состояние, подтверждение, закрытие, номер
	// события и номер повтора тревоги.
	SaveLifecycle(ctx context.Context, tx pgx.Tx, a domainalerts.Alert) error
	// LockAlert — тревога с блокировкой строки до конца транзакции; нет
	// — ErrAlertNotFound.
	LockAlert(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domainalerts.Alert, error)
	// SetDeviceSite — проекция текущей площадки устройства (R1.3.7);
	// false — событие старее записанного.
	SetDeviceSite(ctx context.Context, tx pgx.Tx, tenantID, deviceID, siteID uuid.UUID, at time.Time) (bool, error)
	// DeleteDeviceSite — устройство отвязано от организации контекста.
	DeleteDeviceSite(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) error
	// MoveOpenAlerts — площадка открытых тревог устройства.
	MoveOpenAlerts(ctx context.Context, tx pgx.Tx, deviceID, siteID uuid.UUID) (int, error)
}

// Reminders — планирование и отмена напоминаний (app/repeat.Scheduler;
// 10c/09, RepeatScheduler) в транзакции изменения тревоги.
type Reminders interface {
	Schedule(ctx context.Context, tx pgx.Tx, a domainalerts.Alert, after time.Duration) error
	Cancel(ctx context.Context, tx pgx.Tx, alertID uuid.UUID) error
}

// ErrAlertNotFound — тревоги нет (или она другой организации).
var ErrAlertNotFound = errors.New("monitoring: тревога не найдена")

// Service — оценка показаний и жизненный цикл тревоги (10c/09,
// LifecycleManager).
type Service struct {
	pool      *pg.Pool
	rules     RuleSource
	states    StateStore
	alerts    AlertRepository
	events    msgbus.Publisher
	reminders Reminders
	clock     clock.Clock
}

// Deps — зависимости сервиса. Events — публикатор исходящей таблицы
// rules.outbox; Reminders — планировщик напоминаний (nil — напоминания не
// планируются: тестам, которые их не проверяют, очередь river не нужна).
type Deps struct {
	Pool      *pg.Pool
	Rules     RuleSource
	States    StateStore
	Alerts    AlertRepository
	Events    msgbus.Publisher
	Reminders Reminders
	Clock     clock.Clock
}

// New собирает сервис.
func New(d Deps) *Service {
	return &Service{pool: d.Pool, rules: d.Rules, states: d.States, alerts: d.Alerts, events: d.Events,
		reminders: d.Reminders, clock: d.Clock}
}

// Evaluate оценивает показание r по правилам устройства и возвращает
// созданные тревоги (обычно ни одной).
//
// Идемпотентна по эффекту (00-conventions.md, раздел 11.2): повторная
// доставка того же показания застаёт фазу Firing, и перехода
// BreachConfirmed не происходит; если же фаза была сброшена, а тревога
// по правилу ещё открыта, решение Decide — молчаливое обновление, а гонку
// двух показаний закрывает частичный уникальный индекс ключа подавления
// (Р-4).
func (s *Service) Evaluate(ctx context.Context, r Reading) ([]domainalerts.Alert, error) {
	if r.Buffered {
		return nil, nil
	}
	var created []domainalerts.Alert
	err := s.pool.InTenantTx(ctx, r.TenantID, func(tx pgx.Tx) error {
		created = nil
		rules, err := s.rules.DeviceRules(ctx, tx, r.DeviceID)
		if err != nil || len(rules) == 0 {
			return err
		}
		states, err := s.states.LoadBatch(ctx, tx, r.DeviceID)
		if err != nil {
			return err
		}
		for _, rule := range rules {
			v, ok := r.Values[rule.Metric]
			if !ok || !rule.Enabled {
				continue
			}
			prev := states[rule.ID]
			next, tr := eval.Observe(prev, rule, v, r.ObservedAt)
			if err := s.saveState(ctx, tx, rule.ID, r.DeviceID, prev, next); err != nil {
				return err
			}
			if tr == eval.TransitionRecoveryConfirmed {
				if err := s.onRecoveryConfirmed(ctx, tx, rule, r.DeviceID); err != nil {
					return err
				}
				continue
			}
			if tr != eval.TransitionBreachConfirmed {
				continue
			}
			a, ok, err := s.onBreachConfirmed(ctx, tx, rule, r, v)
			if err != nil {
				return err
			}
			if ok {
				created = append(created, a)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("monitoring: оценка показания: %w", err)
	}
	return created, nil
}

// saveState сохраняет состояние, если оно изменилось. NORMAL не хранится:
// строка удаляется (10c/08, resetOnManualClose).
func (s *Service) saveState(ctx context.Context, tx pgx.Tx, ruleID, deviceID uuid.UUID, prev, next eval.State) error {
	switch {
	case next.IsNormal() && prev.IsNormal():
		return nil
	case next.IsNormal():
		return s.states.Reset(ctx, tx, ruleID, deviceID)
	case next == prev:
		return nil
	default:
		return s.states.Save(ctx, tx, ruleID, deviceID, next, s.clock.Now())
	}
}

// onBreachConfirmed — нарушение подтверждено (10c/09, transactionalFlow):
// открытая тревога по ключу подавления → решение Decide → создание с
// AlertTriggered либо молчаливое обновление (FR-22a: «одна тревога на
// продолжающуюся проблему»). Молчаливое обновление строку не меняет:
// value тревоги — снимок значения, вызвавшего срабатывание (06, раздел
// 1.1), а колонок «последнее значение» модель данных не задаёт.
func (s *Service) onBreachConfirmed(ctx context.Context, tx pgx.Tx, rule domain.Rule, r Reading,
	value float64) (domainalerts.Alert, bool, error) {
	key := domainalerts.DedupKey(rule.TenantID, r.DeviceID, rule.ID, domainalerts.KindThresholdBreach)
	existing, err := s.alerts.FindOpenByDedupKey(ctx, tx, key)
	if err != nil {
		return domainalerts.Alert{}, false, err
	}
	if domainalerts.Decide(existing) == domainalerts.ActionUpdateSilently {
		return domainalerts.Alert{}, false, nil
	}
	seq, err := s.alerts.NextSeq(ctx, tx)
	if err != nil {
		return domainalerts.Alert{}, false, err
	}
	// alert_id присваивается здесь и далее не меняется (FR-22c).
	id, err := domainalerts.NewID()
	if err != nil {
		return domainalerts.Alert{}, false, fmt.Errorf("monitoring: идентификатор тревоги: %w", err)
	}
	a := domainalerts.NewThresholdAlert(id, rule, r.DeviceID, r.SiteID, value, seq, s.clock.Now())
	inserted, err := s.alerts.InsertOpen(ctx, tx, a)
	if err != nil || !inserted {
		// Не вставлена — параллельное показание создало тревогу между
		// поиском и вставкой: штатный исход, обработанный как молчаливое
		// обновление (10c/00, примечание к RESOLVED).
		return domainalerts.Alert{}, false, err
	}
	if err := s.publishTriggered(ctx, tx, a); err != nil {
		return domainalerts.Alert{}, false, err
	}
	// Первое напоминание — через период правила (10c/00: «запланированы
	// повторы раз в repeat_interval»), в той же транзакции.
	if err := s.schedule(ctx, tx, a, rule.RepeatInterval); err != nil {
		return domainalerts.Alert{}, false, err
	}
	return a, true, nil
}

// schedule ставит напоминание по тревоге a через after (0 — не ставит).
func (s *Service) schedule(ctx context.Context, tx pgx.Tx, a domainalerts.Alert, after time.Duration) error {
	if s.reminders == nil {
		return nil
	}
	return s.reminders.Schedule(ctx, tx, a, after)
}

// Remind — напоминание по тревоге alertID организации tenantID, задание с
// номером повтора expected (10c/11, workFlow). В ОДНОЙ транзакции:
//
//  1. строка тревоги блокируется (SELECT … FOR UPDATE) — подтверждение,
//     зафиксированное раньше, задание видит; подтверждение позже ждёт
//     его окончания (10c/11, lockRule: проверка состояния работает только
//     под блокировкой);
//  2. тревога не в FIRING (подтверждена, закрыта) или номер повтора ушёл
//     вперёд (задание устарело) — ничего не отправляется;
//  3. номер повтора +1, новый seq, AlertTriggered с repeat_index > 0;
//  4. следующее напоминание — через текущий период правила;
//  5. complete — завершение задания river в той же транзакции: отказ
//     после фиксации не даёт второго напоминания с тем же номером.
//
// Тревоги нет (организация удалена, строка недоступна) — задание
// завершается без напоминания.
func (s *Service) Remind(ctx context.Context, tenantID, alertID uuid.UUID, expected int32, complete func(pgx.Tx) error) error {
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		a, err := s.alerts.LockAlert(ctx, tx, alertID)
		if errors.Is(err, ErrAlertNotFound) {
			return complete(tx)
		}
		if err != nil {
			return err
		}
		if a.RepeatIndex != expected || a.RegisterRepeat() != nil {
			return complete(tx)
		}
		interval, err := s.repeatInterval(ctx, tx, a)
		if err != nil {
			return err
		}
		seq, err := s.alerts.NextSeq(ctx, tx)
		if err != nil {
			return err
		}
		a.Seq = seq
		if err := s.alerts.SaveLifecycle(ctx, tx, a); err != nil {
			return err
		}
		if err := s.publishTriggered(ctx, tx, a); err != nil {
			return err
		}
		if err := s.schedule(ctx, tx, a, interval); err != nil {
			return err
		}
		return complete(tx)
	})
	if err != nil {
		return fmt.Errorf("monitoring: напоминание по тревоге: %w", err)
	}
	return nil
}

// repeatInterval — период следующего напоминания по тревоге a: у
// тревоги о потере связи — умолчание организации (R0.7.7), у тревоги по
// правилу — текущий период правила; правила нет — напоминаний больше нет
// (его открытые тревоги закрывает удаление, R0.7.3).
func (s *Service) repeatInterval(ctx context.Context, tx pgx.Tx, a domainalerts.Alert) (time.Duration, error) {
	if a.Kind == domainalerts.KindDeviceOffline {
		return domainalerts.OfflineRepeatInterval, nil
	}
	interval, ok, err := s.rules.RepeatInterval(ctx, tx, a.RuleID)
	if err != nil || !ok {
		return 0, err
	}
	return interval, nil
}

// onRecoveryConfirmed — возврат подтверждён (FR-22b; 10c/00: «Recovering
// → RESOLVED: гистерезис удерживается в течение выдержки»): открытая
// тревога правила на устройстве — FIRING или ACKNOWLEDGED — закрывается
// основанием RECOVERY_CONFIRMED, напоминания отменяются,
// AlertStateChanged (актор SYSTEM). Открытой тревоги нет (закрыта
// вручную или удалением правила) — закрывать нечего. Ключ подавления
// освобождается частичным индексом: следующее нарушение — новая тревога.
func (s *Service) onRecoveryConfirmed(ctx context.Context, tx pgx.Tx, rule domain.Rule, deviceID uuid.UUID) error {
	open, err := s.alerts.FindOpenByDedupKey(ctx, tx,
		domainalerts.DedupKey(rule.TenantID, deviceID, rule.ID, domainalerts.KindThresholdBreach))
	if err != nil || open == nil {
		return err
	}
	a, err := s.alerts.LockAlert(ctx, tx, open.ID)
	if err != nil {
		return err
	}
	if !a.IsOpen() {
		// Закрыта между поиском и блокировкой — закрывать нечего.
		return nil
	}
	if err := a.Resolve(domainalerts.ResolutionRecoveryConfirmed, s.clock.Now()); err != nil {
		return err
	}
	_, err = s.changeState(ctx, tx, a, domainalerts.System)
	return err
}

// OnDeviceOffline — устройство не прислало признак живости дольше порога
// (device.status.changed: OFFLINE, HEARTBEAT_TIMEOUT; FR-23, US-505):
// тревога о потере связи создаётся сразу, без выдержки, с собственным
// alert_id, событием AlertTriggered и первым напоминанием через
// OfflineRepeatInterval — в одной транзакции (10c/09, offlineFlow).
// Открытая тревога о потере связи уже есть (повтор события, повторный
// засев индекса присутствия) — новая не создаётся (решение Decide,
// частичный индекс); возвращается false. at — момент обнаружения
// (changed_at события).
func (s *Service) OnDeviceOffline(ctx context.Context, tenantID, deviceID, siteID uuid.UUID, at time.Time) (domainalerts.Alert, bool, error) {
	return s.OnDeviceOfflineReason(ctx, tenantID, deviceID, siteID, at, domainalerts.OfflineHeartbeatTimeout)
}

// OnDeviceOfflineReason — тревога о потере связи с причиной reason
// (R1.2.5): HEARTBEAT_TIMEOUT — признака живости нет дольше порога,
// NOT_RETURNED_AFTER_MAINTENANCE — устройство отключилось штатно и не
// вернулось к сроку. В остальном — как OnDeviceOffline: одна открытая
// тревога о потере связи на устройство, какой бы ни была причина.
func (s *Service) OnDeviceOfflineReason(ctx context.Context, tenantID, deviceID, siteID uuid.UUID, at time.Time,
	reason domainalerts.OfflineReason) (domainalerts.Alert, bool, error) {
	var (
		created domainalerts.Alert
		ok      bool
	)
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		existing, err := s.alerts.FindOpenByDedupKey(ctx, tx,
			domainalerts.DedupKey(tenantID, deviceID, uuid.Nil, domainalerts.KindDeviceOffline))
		if err != nil {
			return err
		}
		if domainalerts.Decide(existing) == domainalerts.ActionUpdateSilently {
			return nil
		}
		seq, err := s.alerts.NextSeq(ctx, tx)
		if err != nil {
			return err
		}
		id, err := domainalerts.NewID()
		if err != nil {
			return fmt.Errorf("monitoring: идентификатор тревоги: %w", err)
		}
		a := domainalerts.NewOfflineAlert(id, tenantID, deviceID, siteID, seq, at, reason)
		inserted, err := s.alerts.InsertOpen(ctx, tx, a)
		if err != nil || !inserted {
			return err
		}
		if err := s.publishTriggered(ctx, tx, a); err != nil {
			return err
		}
		if err := s.schedule(ctx, tx, a, domainalerts.OfflineRepeatInterval); err != nil {
			return err
		}
		created, ok = a, true
		return nil
	})
	if err != nil {
		return domainalerts.Alert{}, false, fmt.Errorf("monitoring: тревога о потере связи: %w", err)
	}
	return created, ok, nil
}

// OnDeviceSiteChanged — устройство закреплено, перенесено или откреплено
// (device.binding.changed: SITE_ASSIGNED, SITE_CHANGED, SITE_DETACHED,
// BOUND; FR-57, R1.3.7; сверка R0.10.6, G2-32). В одной транзакции:
// проекция площадки устройства (effectiveSiteId его правил) и площадка
// его открытых тревог (10c, lifecycle: «площадка открытых тревог
// обновляется») — открытая тревога видна тем, кому видно устройство
// сейчас (authorization-model.md, раздел 1.1: «доступ следует за
// устройством»); закрытые сохраняют снимок. Событие старее записанного —
// без изменений (повтор, переигранная история). Возвращает число
// перенесённых тревог.
func (s *Service) OnDeviceSiteChanged(ctx context.Context, tenantID, deviceID, siteID uuid.UUID, at time.Time) (int, error) {
	moved := 0
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		applied, err := s.alerts.SetDeviceSite(ctx, tx, tenantID, deviceID, siteID, at)
		if err != nil || !applied {
			return err
		}
		moved, err = s.alerts.MoveOpenAlerts(ctx, tx, deviceID, siteID)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("monitoring: площадка устройства: %w", err)
	}
	return moved, nil
}

// OnDeviceUnplaced — устройство отвязано от организации tenantID
// (UNBOUND, FORCE_REBOUND): проекция его площадки в ней удаляется.
// Открытые тревоги закрывает событие Device Runtime (DEVICE_UNBOUND).
func (s *Service) OnDeviceUnplaced(ctx context.Context, tenantID, deviceID uuid.UUID) error {
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		return s.alerts.DeleteDeviceSite(ctx, tx, deviceID)
	})
	if err != nil {
		return fmt.Errorf("monitoring: проекция площадки устройства: %w", err)
	}
	return nil
}

// OnDeviceOnline — устройство вернулось в сеть (ONLINE, RECONNECT):
// открытая тревога о потере связи закрывается основанием DEVICE_ONLINE
// (10c/06, reasonPolicy). Тревоги по правилам не трогаются: их закрывает
// возврат значения за гистерезис (R0.7.6). Возвращает число закрытых.
func (s *Service) OnDeviceOnline(ctx context.Context, tenantID, deviceID uuid.UUID) (int, error) {
	return s.closeDevice(ctx, tenantID, deviceID, domainalerts.ResolutionDeviceOnline, false, domainalerts.KindDeviceOffline)
}

// OnDeviceUnbound — устройство отвязано от организации (OFFLINE,
// DEVICE_UNBOUND) или его сертификат отозван без отвязки (OFFLINE,
// CERTIFICATE_REVOKED, R1.6.2): все открытые тревоги устройства — и о
// потере связи, и по правилам — закрываются основанием DEVICE_UNBOUND
// (10c/06, reasonPolicy), состояние оценки
// его правил сбрасывается (06-data-contracts.md, раздел 3.4: «активные
// тревоги устройства закрываются… иначе они остались бы в состоянии
// FIRING навсегда»; 10c/06, closeOnAdminActionRule). Возвращает число
// закрытых.
func (s *Service) OnDeviceUnbound(ctx context.Context, tenantID, deviceID uuid.UUID) (int, error) {
	return s.closeDevice(ctx, tenantID, deviceID, domainalerts.ResolutionDeviceUnbound, true)
}

// closeDevice закрывает открытые тревоги устройства видов kinds (пусто —
// всех) основанием r; resetStates — заодно сбросить состояние оценки
// правил устройства.
func (s *Service) closeDevice(ctx context.Context, tenantID, deviceID uuid.UUID, r domainalerts.Resolution,
	resetStates bool, kinds ...domainalerts.Kind) (int, error) {
	var closed int
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		closed = 0
		open, err := s.alerts.LockOpenByDevice(ctx, tx, deviceID, kinds...)
		if err != nil {
			return err
		}
		now := s.clock.Now()
		for _, a := range open {
			if err := a.Resolve(r, now); err != nil {
				return err
			}
			if _, err := s.changeState(ctx, tx, a, domainalerts.System); err != nil {
				return err
			}
			closed++
		}
		if resetStates {
			return s.states.ResetDevice(ctx, tx, deviceID)
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("monitoring: закрытие тревог устройства: %w", err)
	}
	return closed, nil
}

// CloseRuleAlerts закрывает открытые тревоги удалённого правила ruleID
// основанием RULE_DELETED (10c/09, ruleDeletedFlow) в транзакции tx
// удаления правила: иначе тревога ссылалась бы на правило, которого нет,
// — её нельзя ни объяснить, ни закрыть автоматически (критерий возврата
// задан правилом). Актор — SYSTEM: закрытие — следствие удаления, кто
// удалил правило — в журнале действий (ACTIVITY_LOG, R2.7.1).
func (s *Service) CloseRuleAlerts(ctx context.Context, tx pgx.Tx, ruleID uuid.UUID) error {
	open, err := s.alerts.LockOpenByRule(ctx, tx, ruleID)
	if err != nil {
		return err
	}
	now := s.clock.Now()
	for _, a := range open {
		if err := a.Resolve(domainalerts.ResolutionRuleDeleted, now); err != nil {
			return err
		}
		if _, err := s.changeState(ctx, tx, a, domainalerts.System); err != nil {
			return err
		}
	}
	return nil
}

// changeState записывает перешедшую тревогу a с новым номером события,
// отменяет запланированные напоминания (тревога вышла из FIRING:
// подтверждена или закрыта — 10c/11, cancelSemantics; R0.7.5) и
// публикует AlertStateChanged — всё в транзакции перехода. Возвращает
// тревогу с новым номером события.
func (s *Service) changeState(ctx context.Context, tx pgx.Tx, a domainalerts.Alert,
	actor domainalerts.Actor) (domainalerts.Alert, error) {
	seq, err := s.alerts.NextSeq(ctx, tx)
	if err != nil {
		return domainalerts.Alert{}, err
	}
	a.Seq = seq
	if err := s.alerts.SaveLifecycle(ctx, tx, a); err != nil {
		return domainalerts.Alert{}, err
	}
	if s.reminders != nil && a.State != domainalerts.StateFiring {
		if err := s.reminders.Cancel(ctx, tx, a.ID); err != nil {
			return domainalerts.Alert{}, err
		}
	}
	return a, s.publishStateChanged(ctx, tx, a, actor)
}

// AcknowledgeAlert — port.MonitoringRules (FR-29; US-602): подтверждение
// тревоги пользователем req.AcknowledgedByUserID под блокировкой её
// строки — FIRING → ACKNOWLEDGED, отмена запланированных напоминаний и
// AlertStateChanged (актор USER) в одной транзакции. Повторное
// подтверждение идемпотентно: тревога возвращается как есть, без
// события. Закрытая — apperr.Conflict (409 «тревога уже разрешена»);
// чужая и несуществующая — apperr.NotFound.
func (s *Service) AcknowledgeAlert(ctx context.Context, req port.AcknowledgeAlertRequest) (port.AcknowledgeAlertResponse, error) {
	if req.TenantID == uuid.Nil || req.AcknowledgedByUserID == uuid.Nil {
		return port.AcknowledgeAlertResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "организация и подтверждающий обязательны", Code: "required"})
	}
	var out domainalerts.Alert
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		a, err := s.alerts.LockAlert(ctx, tx, req.AlertID)
		if errors.Is(err, ErrAlertNotFound) {
			return apperr.Wrap(apperr.NotFound, err)
		}
		if err != nil {
			return err
		}
		switch err := a.Acknowledge(req.AcknowledgedByUserID, s.clock.Now()); {
		case errors.Is(err, domainalerts.ErrAlreadyAcknowledged):
			out = a
			return nil
		case errors.Is(err, domainalerts.ErrAlreadyResolved):
			return apperr.Explained(apperr.Conflict, err, "Тревога уже закрыта: подтверждать нечего.")
		case err != nil:
			return err
		}
		out, err = s.changeState(ctx, tx, a, domainalerts.Actor{Type: domainalerts.ActorUser, ID: req.AcknowledgedByUserID})
		return err
	})
	if err != nil {
		return port.AcknowledgeAlertResponse{}, fmt.Errorf("monitoring: подтверждение тревоги: %w", err)
	}
	return port.AcknowledgeAlertResponse{Alert: out}, nil
}

// ResolveAlert — port.MonitoringRules (FR-22d; US-506): ручное закрытие
// тревоги пользователем req.ResolvedByUserID с обязательным комментарием
// под блокировкой её строки. В одной транзакции: FIRING или ACKNOWLEDGED
// → RESOLVED с основанием MANUAL, закрывшим и комментарием; сброс
// состояния оценки правила тревоги на её устройстве (10c/08,
// resetOnManualClose: иначе автомат остаётся в фазе Firing, и
// продолжающееся нарушение не создало бы новой тревоги — TC-FR22d-01);
// отмена запланированных напоминаний и AlertStateChanged (актор USER).
// У тревоги о потере связи правила и состояния оценки нет — сбрасывать
// нечего. Закрытая — apperr.Conflict; комментарий вне 3–500 символов —
// apperr.Invalid; чужая и несуществующая — apperr.NotFound.
func (s *Service) ResolveAlert(ctx context.Context, req port.ResolveAlertRequest) (port.ResolveAlertResponse, error) {
	if req.TenantID == uuid.Nil || req.ResolvedByUserID == uuid.Nil {
		return port.ResolveAlertResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "организация и закрывающий обязательны", Code: "required"})
	}
	var out domainalerts.Alert
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		a, err := s.alerts.LockAlert(ctx, tx, req.AlertID)
		if errors.Is(err, ErrAlertNotFound) {
			return apperr.Wrap(apperr.NotFound, err)
		}
		if err != nil {
			return err
		}
		switch err := a.ResolveManually(req.ResolvedByUserID, req.Comment, s.clock.Now()); {
		case errors.Is(err, domainalerts.ErrResolutionComment):
			return apperr.InvalidInput(apperr.Violation{
				Pointer: "/comment", Detail: "комментарий — от 3 до 500 символов", Code: "length"})
		case errors.Is(err, domainalerts.ErrAlreadyResolved):
			return apperr.Explained(apperr.Conflict, err, "Тревога уже закрыта.")
		case err != nil:
			return err
		}
		if a.RuleID != uuid.Nil {
			if err := s.states.Reset(ctx, tx, a.RuleID, a.DeviceID); err != nil {
				return err
			}
		}
		out, err = s.changeState(ctx, tx, a, domainalerts.Actor{Type: domainalerts.ActorUser, ID: req.ResolvedByUserID})
		return err
	})
	if err != nil {
		return port.ResolveAlertResponse{}, fmt.Errorf("monitoring: ручное закрытие тревоги: %w", err)
	}
	return port.ResolveAlertResponse{Alert: out}, nil
}
