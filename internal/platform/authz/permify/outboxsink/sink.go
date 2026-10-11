// Package outboxsink — получатель записей RELATION исходящих таблиц для
// Permify (10e/06-outbox-publisher.puml, RelationSink; R1.3.2): переводит
// изменения relation.Change в запись и удаление кортежей движка. Отдельный
// пакет, а не часть permify: клиент permify нужен и testkit, а получатель
// зависит от outbox, msgbus и pg, которые сами тестируются через testkit.
package outboxsink

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/outbox"
)

// RelationConsumer — имя получателя отношений в очереди неразобранных
// сообщений (consumer_group строки platform.failed_messages).
const RelationConsumer = "authz.relations"

// Sink — получатель записей RELATION одной исходящей таблицы
// (outbox.Sink; 10e/06-outbox-publisher.puml, RelationSink): применяет
// изменение в Permify — удаление по фильтру, затем запись кортежа.
//
// Записи, которые движок отвергал бы всегда (тело не разбирается,
// кортеж не соответствует схеме, тип сущности не принадлежит владельцу
// таблицы), уходят в очередь неразобранных сообщений и считаются
// обработанными (сверка R0.10.6, G1-54): отвергнутая запись иначе
// задержала бы свой ключ навсегда — публикатор берёт только «голову»
// ключа. Отказ самого движка (недоступен, неверный ключ, арендатор без
// схемы) — временный: пакет повторяется с отсрочкой, ключи ждут.
type Sink struct {
	client   *permify.Client
	table    outbox.Table
	entities map[string]bool
	dlq      msgbus.DeadLetterSink
	clock    clock.Clock
	logger   *slog.Logger
	applied  metric.Int64Counter
	rejected metric.Int64Counter
}

// SinkOptions — необязательные параметры Sink.
type SinkOptions struct {
	Clock         clock.Clock
	Logger        *slog.Logger
	MeterProvider metric.MeterProvider
}

// New возвращает получатель записей таблицы t, которому разрешено
// писать отношения только сущностей entityTypes: tenants.outbox —
// organization и site, devices.outbox — device (authorization-model.md,
// раздел 4: у каждого публикатора свой владелец данных).
func New(c *permify.Client, t outbox.Table, entityTypes []string, dlq msgbus.DeadLetterSink, o SinkOptions) (*Sink, error) {
	if c == nil || dlq == nil || len(entityTypes) == 0 {
		return nil, errors.New("permify: получателю отношений нужны клиент, очередь неразобранных и типы сущностей")
	}
	if o.Clock == nil {
		o.Clock = clock.System{}
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.MeterProvider == nil {
		o.MeterProvider = otelapi.GetMeterProvider()
	}
	entities := map[string]bool{}
	for _, e := range entityTypes {
		if !permify.HasEntity(e) {
			return nil, fmt.Errorf("permify: нет типа сущности %q", e)
		}
		entities[e] = true
	}
	meter := o.MeterProvider.Meter("alveola/internal/platform/authz/permify/outboxsink")
	applied, err := meter.Int64Counter("alveola_authz_relations_applied",
		metric.WithDescription("Записи отношений, применённые в движке авторизации"))
	if err != nil {
		return nil, err
	}
	rejected, err := meter.Int64Counter("alveola_authz_relations_rejected",
		metric.WithDescription("Записи отношений, отвергнутые как дефект и отправленные в очередь неразобранных"))
	if err != nil {
		return nil, err
	}
	return &Sink{client: c, table: t, entities: entities, dlq: dlq, clock: o.Clock, logger: o.Logger,
		applied: applied, rejected: rejected}, nil
}

// Publish применяет записи по порядку: публикатор уже упорядочил их
// (приоритет, ключ, seq) и дал не больше одной записи на ключ. Ошибка
// движка прерывает пакет; применённые записи пакета при повторе
// применятся снова — удаление и запись в Permify идемпотентны.
func (s *Sink) Publish(ctx context.Context, msgs []outbox.Message) error {
	attrs := metric.WithAttributes(attribute.String("table", s.table.String()))
	for _, m := range msgs {
		del, write, err := s.decode(m)
		if err != nil {
			if err := s.reject(ctx, m, err); err != nil {
				return err
			}
			s.rejected.Add(ctx, 1, attrs)
			continue
		}
		if del != nil {
			if _, err := s.client.Delete(ctx, *del); err != nil {
				return fmt.Errorf("permify: удаление по записи %s: %w", m.ID, err)
			}
		}
		if write != nil {
			if _, err := s.client.Write(ctx, []permify.Tuple{*write}); err != nil {
				return fmt.Errorf("permify: запись по записи %s: %w", m.ID, err)
			}
		}
		s.applied.Add(ctx, 1, attrs)
	}
	return nil
}

// errForeignEntity — запись затрагивает сущность, которой владеет другой
// модуль: публикатор пишет только свои типы (authorization-model.md,
// раздел 4).
var errForeignEntity = errors.New("permify: тип сущности не принадлежит владельцу исходящей таблицы")

// decode разбирает и проверяет запись: ошибка — дефект записи.
func (s *Sink) decode(m outbox.Message) (*permify.Filter, *permify.Tuple, error) {
	if m.Kind != outbox.KindRelation {
		return nil, nil, fmt.Errorf("permify: запись вида %s вместо RELATION", m.Kind)
	}
	c, err := relation.Decode(m.Payload)
	if err != nil {
		return nil, nil, err
	}
	var (
		del   *permify.Filter
		write *permify.Tuple
	)
	if d := c.Delete; d != nil {
		f := permify.Filter{EntityType: d.EntityType, EntityIDs: d.EntityIDs, Relation: d.Relation,
			SubjectType: d.SubjectType, SubjectIDs: d.SubjectIDs}
		if !s.entities[f.EntityType] {
			return nil, nil, fmt.Errorf("%w: %s", errForeignEntity, f.EntityType)
		}
		if err := f.Validate(); err != nil {
			return nil, nil, err
		}
		del = &f
	}
	if w := c.Write; w != nil {
		t := permify.Tuple{Entity: permify.Entity{Type: w.Entity.Type, ID: w.Entity.ID}, Relation: w.Relation,
			Subject: permify.Subject{Type: w.Subject.Type, ID: w.Subject.ID}}
		if !s.entities[t.Entity.Type] {
			return nil, nil, fmt.Errorf("%w: %s", errForeignEntity, t.Entity.Type)
		}
		if err := t.Validate(); err != nil {
			return nil, nil, err
		}
		write = &t
	}
	return del, write, nil
}

// reject отправляет дефектную запись в очередь неразобранных. Ошибка
// записи в очередь — пакет повторяется: запись не теряется молча.
func (s *Sink) reject(ctx context.Context, m outbox.Message, cause error) error {
	s.logger.ErrorContext(ctx, "запись отношения отвергнута как дефект", "table", s.table.String(),
		"event_id", m.ID, "relation_key", m.Key, "err", cause)
	err := s.dlq.Put(ctx, msgbus.DeadLetter{
		ID:              msgbus.DeadLetterID(RelationConsumer, m.ID),
		TenantID:        m.TenantID,
		OriginalTopic:   s.table.String(),
		OriginalKey:     []byte(m.Key),
		OriginalPayload: m.Payload,
		OriginalHeaders: map[string]string{"event_id": m.ID.String(), "kind": string(m.Kind), "op": string(m.Op),
			"traceparent": m.Traceparent},
		FailureClass:   msgbus.FailureSchemaInvalid,
		FailureMessage: cause.Error(),
		Replayable:     false,
		ConsumerGroup:  RelationConsumer,
		FailedAt:       s.clock.Now(),
		RetryCount:     m.Attempts,
	})
	if err != nil {
		return fmt.Errorf("permify: очередь неразобранных: %w", err)
	}
	return nil
}

// Проверка на этапе компиляции.
var _ outbox.Sink = (*Sink)(nil)
