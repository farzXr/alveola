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
// тревог удалённого правила (R0.7.3). Напоминания — R0.7.4,
// подтверждение — R0.7.5, закрытие по возврату — R0.7.6, тревога о
// потере связи — R0.7.7.
package alerts

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/monitoring/domain"
	domainalerts "alveola/internal/monitoring/domain/alerts"
	"alveola/internal/monitoring/domain/eval"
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
}

// StateStore — состояние оценки (10c/08). Отсутствие строки — NORMAL.
type StateStore interface {
	LoadBatch(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (map[uuid.UUID]eval.State, error)
	Save(ctx context.Context, tx pgx.Tx, ruleID, deviceID uuid.UUID, st eval.State, at time.Time) error
	Reset(ctx context.Context, tx pgx.Tx, ruleID, deviceID uuid.UUID) error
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
	// SaveLifecycle записывает состояние, подтверждение, закрытие, номер
	// события и номер повтора тревоги.
	SaveLifecycle(ctx context.Context, tx pgx.Tx, a domainalerts.Alert) error
}

// Service — оценка показаний и жизненный цикл тревоги (10c/09,
// LifecycleManager).
type Service struct {
	pool   *pg.Pool
	rules  RuleSource
	states StateStore
	alerts AlertRepository
	events msgbus.Publisher
	clock  clock.Clock
}

// New собирает сервис. events — публикатор исходящей таблицы rules.outbox.
func New(pool *pg.Pool, rules RuleSource, states StateStore, alerts AlertRepository, events msgbus.Publisher, clk clock.Clock) *Service {
	return &Service{pool: pool, rules: rules, states: states, alerts: alerts, events: events, clock: clk}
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
	return a, true, nil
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
		if err := s.changeState(ctx, tx, a, domainalerts.System); err != nil {
			return err
		}
	}
	return nil
}

// changeState записывает перешедшую тревогу a с новым номером события и
// публикует AlertStateChanged в той же транзакции.
func (s *Service) changeState(ctx context.Context, tx pgx.Tx, a domainalerts.Alert, actor domainalerts.Actor) error {
	seq, err := s.alerts.NextSeq(ctx, tx)
	if err != nil {
		return err
	}
	a.Seq = seq
	if err := s.alerts.SaveLifecycle(ctx, tx, a); err != nil {
		return err
	}
	return s.publishStateChanged(ctx, tx, a, actor)
}
