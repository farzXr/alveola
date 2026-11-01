package kafka

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/outbox"
)

// Заголовки конверта (06-data-contracts.md, раздел 3.0).
const (
	headerEventID     = "event_id"
	headerEventType   = "event_type"
	headerTenantID    = "tenant_id"
	headerTraceparent = "traceparent"
	headerProducer    = "producer"
)

// tablePublisher — msgbus.Publisher модуля поверх outbox.Writer его схемы;
// relay — публикатор outbox этой таблицы, передающий записи в Kafka.
type tablePublisher struct {
	writer *outbox.Writer
	relay  *outbox.Publisher
	sink   *sink
}

// Publish записывает событие в outbox в транзакции tx (как в inproc: путь
// события до фиксации от драйвера шины не зависит).
func (p *tablePublisher) Publish(ctx context.Context, tx pgx.Tx, e msgbus.Event) error {
	_, err := p.writer.Enqueue(ctx, tx, outbox.Message{
		ID:          e.ID,
		TenantID:    e.TenantID,
		Key:         e.Key,
		Kind:        outbox.KindDomainEvent,
		Topic:       e.Topic,
		EventType:   e.Type,
		Payload:     e.Payload,
		Traceparent: e.Traceparent,
		CreatedAt:   e.OccurredAt,
	})
	return err
}

// sink — получатель публикатора outbox таблицы (outbox.Sink): записывает
// пакет в Kafka клиентом принципала-владельца таблицы.
type sink struct {
	bus       *Bus
	table     outbox.Table
	principal string
	// cl — клиент принципала; назначается в Run до запуска публикатора.
	cl *kgo.Client
}

// Publish записывает пакет в Kafka и возвращает управление, когда все
// записи подтверждены брокером (acks=all) или одна из них отвергнута.
// Ошибка — публикатор outbox повторит пакет целиком с отсрочкой; повтор
// уже записанных событий отсекает потребитель по event_id, а
// идемпотентный производитель — повтор внутри сеанса клиента.
//
// Порядок ключа сохраняется: в пакете не больше одной записи на ключ
// (outbox.Sink), следующая запись ключа уходит только после отметки
// предыдущей, а одинаковый ключ — один и тот же раздел (разбиение по
// murmur2, как у клиентов Java, — Kafka Connect R2.2.5 разбивает так же).
func (s *sink) Publish(ctx context.Context, msgs []outbox.Message) error {
	recs := make([]*kgo.Record, 0, len(msgs))
	for _, m := range msgs {
		if m.Kind != outbox.KindDomainEvent {
			// Как в inproc: отношения движка авторизации шина не передаёт.
			return fmt.Errorf("msgbus/kafka: запись %s вида %s не является доменным событием", m.ID, m.Kind)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, s.bus.opts.DeliveryTimeout)
	defer cancel()
	for _, m := range msgs {
		rec, err := s.record(ctx, m)
		if err != nil {
			return fmt.Errorf("msgbus/kafka: событие %s outbox %s: %w", m.ID, s.table, err)
		}
		recs = append(recs, rec)
	}
	err := s.cl.ProduceSync(ctx, recs...).FirstErr()
	if err == nil {
		return nil
	}
	err = fmt.Errorf("msgbus/kafka: запись outbox %s принципалом %s: %w", s.table, s.principal, err)
	if authError(err) {
		s.bus.fail(err)
	}
	return err
}

// record — запись Kafka события outbox: ключ партиционирования, тело,
// заголовки конверта; отметка времени записи — момент события. С реестром
// схем тело — Avro в формате Confluent и заголовок schema_id (R2.2.3).
func (s *sink) record(ctx context.Context, m outbox.Message) (*kgo.Record, error) {
	value := []byte(m.Payload)
	var schemaID []byte
	if s.bus.schemas != nil {
		v, id, err := s.bus.schemas.encode(ctx, m.Topic, m.Payload)
		if err != nil {
			return nil, err
		}
		value, schemaID = v, schemaIDHeader(id)
	}
	h := []kgo.RecordHeader{
		{Key: headerEventID, Value: []byte(m.ID.String())},
		{Key: headerEventType, Value: []byte(m.EventType)},
	}
	if m.TenantID != uuid.Nil {
		h = append(h, kgo.RecordHeader{Key: headerTenantID, Value: []byte(m.TenantID.String())})
	}
	if m.Traceparent != "" {
		h = append(h, kgo.RecordHeader{Key: headerTraceparent, Value: []byte(m.Traceparent)})
	}
	if schemaID != nil {
		h = append(h, kgo.RecordHeader{Key: headerSchemaID, Value: schemaID})
	}
	h = append(h, kgo.RecordHeader{Key: headerProducer, Value: []byte(s.bus.opts.Producer)})
	return &kgo.Record{
		Topic:     m.Topic,
		Key:       []byte(m.Key),
		Value:     value,
		Headers:   h,
		Timestamp: m.CreatedAt,
	}, nil
}

// producerOpts — параметры клиентов-производителей: подтверждение всех
// реплик ISR и идемпотентность (умолчания franz-go, заданы явно — от них
// зависит NFR-REL-2), сжатие zstd.
//
// Предельное время записи задаёт контекст ProduceSync (DeliveryTimeout), а
// не RecordDeliveryTimeout: franz-go отсчитывает его от отметки времени
// записи, а она — момент события, и событие из накопившегося outbox
// отвергалось бы клиентом, не дойдя до брокера.
func (b *Bus) producerOpts() []kgo.Opt {
	return []kgo.Opt{
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.ProducerBatchCompression(kgo.ZstdCompression(), kgo.NoCompression()),
	}
}
