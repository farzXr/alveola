// Package alerts — оценка проверенного показания и порождение тревоги
// (C4 L4 10c, README «Путь показания»: Effective Rule Resolver →
// Threshold Evaluator ↔ Rule State Store → Alert Lifecycle Manager ↔
// Deduplicator → Alert Repository + Alert Outbox Writer).
//
// Все шаги — в ОДНОЙ транзакции с контекстом организации: состояние
// оценки, тревога и событие alerts.events фиксируются вместе или не
// фиксируются вовсе. Прямая публикация после фиксации была бы двойной
// записью: отказ между ними давал бы тревогу без оповещения.
//
// Объём R0.3.5 — срабатывание (AlertTriggered). Подтверждение, закрытие
// по возврату и по удалению правила, напоминания — R0.7.3–R0.7.6.
package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/monitoring/domain"
	domainalerts "alveola/internal/monitoring/domain/alerts"
	"alveola/internal/monitoring/domain/eval"
	"alveola/internal/monitoring/port"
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

// AlertRepository — тревоги (10c/12).
type AlertRepository interface {
	// NextSeq — следующий номер события тревоги.
	NextSeq(ctx context.Context, tx pgx.Tx) (int64, error)
	// InsertOpen добавляет открытую тревогу; false — по её ключу
	// подавления уже есть открытая тревога (частичный уникальный индекс),
	// и новая не создана.
	InsertOpen(ctx context.Context, tx pgx.Tx, a domainalerts.Alert) (bool, error)
}

// Service — оценка показаний.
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
// по правилу ещё открыта, вторую тревогу не даёт частичный уникальный
// индекс ключа подавления (Р-4).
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
			a, ok, err := s.trigger(ctx, tx, rule, r, v)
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

// trigger создаёт тревогу и в той же транзакции записывает AlertTriggered
// в rules.outbox. alert_id присваивается здесь и далее не меняется
// (FR-22c); ключ партиционирования события — alert_id (06, раздел 3).
func (s *Service) trigger(ctx context.Context, tx pgx.Tx, rule domain.Rule, r Reading, value float64) (domainalerts.Alert, bool, error) {
	seq, err := s.alerts.NextSeq(ctx, tx)
	if err != nil {
		return domainalerts.Alert{}, false, err
	}
	id, err := domainalerts.NewID()
	if err != nil {
		return domainalerts.Alert{}, false, fmt.Errorf("monitoring: идентификатор тревоги: %w", err)
	}
	a := domainalerts.NewThresholdAlert(id, rule, r.DeviceID, r.SiteID, value, seq, s.clock.Now())
	inserted, err := s.alerts.InsertOpen(ctx, tx, a)
	if err != nil || !inserted {
		return domainalerts.Alert{}, false, err
	}
	payload, err := json.Marshal(TriggeredEvent(a))
	if err != nil {
		return domainalerts.Alert{}, false, fmt.Errorf("monitoring: тело AlertTriggered: %w", err)
	}
	if err := s.events.Publish(ctx, tx, msgbus.Event{
		Topic:      port.TopicAlertEvents,
		Type:       port.EventTypeAlertTriggered,
		TenantID:   a.TenantID,
		Key:        a.ID.String(),
		Payload:    payload,
		OccurredAt: a.TriggeredAt,
	}); err != nil {
		return domainalerts.Alert{}, false, err
	}
	return a, true, nil
}

// TriggeredEvent — тело AlertTriggered для тревоги a (AlertEvent.avsc).
func TriggeredEvent(a domainalerts.Alert) port.AlertTriggeredEvent {
	payload := port.AlertTriggered{
		DeviceID:    a.DeviceID,
		Kind:        string(a.Kind),
		Severity:    string(a.Severity),
		DedupKey:    a.DedupKey,
		RepeatIndex: a.RepeatIndex,
	}
	if a.SiteID != uuid.Nil {
		site := a.SiteID
		payload.SiteID = &site
	}
	if a.RuleID != uuid.Nil {
		rule, metric, value, threshold := a.RuleID, string(a.Metric), a.Value, a.Threshold
		payload.RuleID, payload.Metric, payload.Value, payload.Threshold = &rule, &metric, &value, &threshold
	}
	return port.AlertTriggeredEvent{
		AlertID:    a.ID,
		TenantID:   a.TenantID,
		Seq:        a.Seq,
		OccurredAt: msgbus.At(a.TriggeredAt),
		Payload:    payload,
	}
}
