package kafka

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/avro"
	"alveola/internal/platform/schemareg"
)

// headerSchemaID — идентификатор схемы тела в реестре (06-data-contracts.md,
// раздел 3.0), десятичным текстом, как остальные заголовки конверта;
// дублирует префикс формата Confluent в теле.
const headerSchemaID = "schema_id"

// Registry — реестр схем для шины: поиск идентификатора своей схемы и
// схема записавшего по идентификатору (schemareg.Client). Регистрирует
// схемы задача миграций, а не шина.
type Registry interface {
	Lookup(ctx context.Context, subject, text string) (int32, error)
	SchemaByID(ctx context.Context, id int32) (string, error)
}

// schemas — кодирование тела событий Avro по реестру (R2.2.3): запись —
// схемой топика из каталога бинаря, чтение — схемой записавшего по
// идентификатору из префикса тела с проекцией на схему каталога.
type schemas struct {
	catalog *avro.Catalog
	reg     Registry

	mu      sync.Mutex
	ids     map[string]int32
	writers map[int32]*avro.Schema
}

func newSchemas(catalog *avro.Catalog, reg Registry) *schemas {
	return &schemas{catalog: catalog, reg: reg, ids: map[string]int32{}, writers: map[int32]*avro.Schema{}}
}

// encode — тело записи Kafka из JSON тела события: формат Confluent с
// идентификатором схемы топика. Ошибка — запись не выполняется (публикатор
// outbox повторит пакет): реестр недоступен — повтор поможет; топика нет в
// каталоге, схема не зарегистрирована или тело не соответствует схеме —
// дефект кода или выката, исправляется выпуском, и до него outbox таблицы
// стоит (событие не теряется и не уходит в Kafka с телом вне контракта).
func (s *schemas) encode(ctx context.Context, topic string, payload []byte) ([]byte, int32, error) {
	schema, ok := s.catalog.Schema(topic)
	if !ok {
		return nil, 0, fmt.Errorf("msgbus/kafka: у топика %s нет Avro-схемы в каталоге (06-data-contracts.md, раздел 3)", topic)
	}
	id, err := s.id(ctx, topic, schema)
	if err != nil {
		return nil, 0, err
	}
	body, err := schema.Encode(payload)
	if err != nil {
		return nil, 0, fmt.Errorf("msgbus/kafka: тело события топика %s не соответствует схеме: %w", topic, err)
	}
	return avro.Frame(id, body), id, nil
}

func (s *schemas) id(ctx context.Context, topic string, schema *avro.Schema) (int32, error) {
	s.mu.Lock()
	id, ok := s.ids[topic]
	s.mu.Unlock()
	if ok {
		return id, nil
	}
	id, err := s.reg.Lookup(ctx, avro.Subject(topic), schema.Text())
	if errors.Is(err, schemareg.ErrNotFound) {
		return 0, fmt.Errorf("msgbus/kafka: схема топика %s не зарегистрирована в реестре (задача миграций, alveola migrate schemas): %w", topic, err)
	}
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	s.ids[topic] = id
	s.mu.Unlock()
	return id, nil
}

// decode — JSON тела события из записи Kafka и перечисления, символ
// которых этой версии неизвестен и заменён умолчанием UNKNOWN (их считает
// потребитель, 06-data-contracts.md, раздел 6.1). Тело не в формате
// Confluent передаётся как есть: JSON шины без реестра (dev) и записи
// R2.2.2. Ошибка реестра (недоступен, 5xx) — временная, повтор;
// неизвестный реестру идентификатор и тело, не читаемое схемой, — дефект
// SCHEMA_INVALID.
func (s *schemas) decode(ctx context.Context, topic string, value []byte) ([]byte, []string, error) {
	id, body, framed := avro.Unframe(value)
	if !framed {
		return value, nil, nil
	}
	if s == nil {
		return nil, nil, msgbus.Defect(msgbus.FailureSchemaInvalid,
			errors.New("msgbus/kafka: тело в формате Avro, а реестр схем не настроен (kafka.schema_registry_url)"))
	}
	writer, err := s.writer(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	reader, _ := s.catalog.Schema(topic)
	out, unknown, err := avro.DecodeReporting(writer, reader, body)
	if err != nil {
		return nil, nil, msgbus.Defect(msgbus.FailureSchemaInvalid, fmt.Errorf("msgbus/kafka: тело схемы %d: %w", id, err))
	}
	return out, unknown, nil
}

func (s *schemas) writer(ctx context.Context, id int32) (*avro.Schema, error) {
	s.mu.Lock()
	w, ok := s.writers[id]
	s.mu.Unlock()
	if ok {
		return w, nil
	}
	text, err := s.reg.SchemaByID(ctx, id)
	if err != nil {
		if schemareg.Temporary(err) {
			return nil, fmt.Errorf("msgbus/kafka: схема записавшего %d: %w", id, err)
		}
		return nil, msgbus.Defect(msgbus.FailureSchemaInvalid, fmt.Errorf("msgbus/kafka: схема записавшего %d: %w", id, err))
	}
	w, err = avro.Parse(text)
	if err != nil {
		return nil, msgbus.Defect(msgbus.FailureSchemaInvalid, fmt.Errorf("msgbus/kafka: схема записавшего %d: %w", id, err))
	}
	s.mu.Lock()
	s.writers[id] = w
	s.mu.Unlock()
	return w, nil
}

func schemaIDHeader(id int32) []byte { return strconv.AppendInt(nil, int64(id), 10) }
