// Package rawkafka — источник входного потока конвейера приёма на R2:
// топик telemetry.raw.v1, который пишет мост MQTT → Kafka (R2.2.5). На R0–R1
// тот же порт реализует подписчик MQTT в процессе (adapter/mqtt).
package rawkafka

import (
	"context"
	"time"

	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/telemetry/ingestion/adapter/bus"
	"alveola/internal/telemetry/ingestion/adapter/mqtt"
	"alveola/internal/telemetry/ingestion/app/pipeline"
)

// Topic — топик сырых показаний.
const Topic = "telemetry.raw.v1"

// Group — группа потребителей конвейера приёма (06-data-contracts.md, раздел 3;
// право на группу telemetry.* — deploy/staging/kafka-users.yaml).
const Group = "telemetry.ingestion"

// headerReceivedAt — заголовок записи очереди неразобранных с моментом приёма
// (pipeline.Pipeline).
const headerReceivedAt = "received_at"

// Reader — чтение топика (kafka.Reader).
type Reader interface {
	Poll(ctx context.Context) ([]kafka.Record, error)
	Ack(rec kafka.Record) error
	Close(ctx context.Context) error
}

// Open открывает чтение топика. Вызывается один раз.
type Open func() (Reader, error)

// Source — источник сообщений из telemetry.raw.v1 (реализует
// bus.MessageSource).
//
// Ключ записи — топик MQTT, значение — байты тела устройства без изменений:
// мост не разбирает тело и заполнить схему Avro не может, поэтому устройство
// определяется здесь так же, как у подписчика MQTT, — по топику, который
// проверил ACL брокера. Запись с другим ключом пойдёт дальше без устройства, и
// конвейер отправит её в очередь неразобранных, как и сообщение с чужим топиком
// на R0–R1. Обратный путь из очереди — origin.
type Source struct {
	open   Open
	reader Reader
}

var _ bus.MessageSource = (*Source)(nil)

// NewSource готовит источник.
func NewSource(open Open) *Source { return &Source{open: open} }

// Open подключается к топику.
func (s *Source) Open(context.Context) error {
	r, err := s.open()
	if err != nil {
		return err
	}
	s.reader = r
	return nil
}

// Poll возвращает очередную выборку. Подтверждение каждого сообщения двигает
// смещение группы: неподтверждённое прочитает эта или другая реплика.
func (s *Source) Poll(ctx context.Context) ([]bus.Delivery, error) {
	recs, err := s.reader.Poll(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]bus.Delivery, 0, len(recs))
	for _, rec := range recs {
		topic, received := origin(rec)
		out = append(out, bus.Delivery{
			Message: pipeline.RawMessage{
				Key:        []byte(mqtt.DeviceFromTopic(topic)),
				Value:      rec.Value,
				Headers:    map[string]string{mqtt.HeaderTopic: topic},
				ReceivedAt: received,
			},
			Ack: func() error { return s.reader.Ack(rec) },
		})
	}
	return out, nil
}

// origin — топик MQTT и момент приёма записи. У записи моста это ключ и метка
// записи. Запись, переигранная из очереди неразобранных (R2.2.4), несёт ключ и
// заголовки сообщения конвейера: там ключ уже устройство, топик — в заголовке, а
// метка — момент переигрывания, исходный момент — в заголовке received_at.
func origin(rec kafka.Record) (string, time.Time) {
	topic, ok := rec.Headers[mqtt.HeaderTopic]
	if !ok {
		return string(rec.Key), rec.Time
	}
	received, err := time.Parse(time.RFC3339Nano, rec.Headers[headerReceivedAt])
	if err != nil {
		return topic, rec.Time
	}
	return topic, received
}

// Close отключается от топика.
func (s *Source) Close(ctx context.Context) error {
	if s.reader == nil {
		return nil
	}
	return s.reader.Close(ctx)
}
