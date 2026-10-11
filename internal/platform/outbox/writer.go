package outbox

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/propagation"

	"alveola/internal/platform/clock"
)

// Writer добавляет записи в исходящую таблицу одной схемы. Каждый
// модуль-производитель создаёт свой Writer: NewWriter(outbox.Table("rules"), clk).
type Writer struct {
	table Table
	clock clock.Clock
	// traceparent берётся из спана в ctx тем же форматом W3C, что и в
	// заголовках HTTP (13a-technology-stack.md, раздел 7).
	prop propagation.TraceContext
}

// NewWriter возвращает Writer таблицы t.outbox.
func NewWriter(t Table, clk clock.Clock) (*Writer, error) {
	if err := t.validate(); err != nil {
		return nil, err
	}
	return &Writer{table: t, clock: clk}, nil
}

// Table — таблица, в которую пишет Writer.
func (w *Writer) Table() Table { return w.table }

// Enqueue добавляет запись m в транзакции tx вызывающего — той же, в
// которой выполнено доменное изменение. Транзакция обязательна:
// сигнатура без tx сделала бы возможной запись события отдельно от
// изменения (10e/05-outbox-writer.puml). tx — транзакция InTenantTx с
// контекстом организации m.TenantID: политика WITH CHECK отвергнет
// запись другой организации.
//
// Возвращает запись с заполненными ID, Kind, CreatedAt и Traceparent.
//
// Порядок внутри ключа. seq выдаётся при вставке, а публикатор видит
// запись после фиксации; без дополнительной меры две конкурентные
// транзакции одного ключа могли бы зафиксироваться в порядке, обратном
// seq, и публикатор отдал бы позднюю запись раньше ранней. Поэтому
// Enqueue берёт консультативную блокировку ключа до конца транзакции
// (pg_advisory_xact_lock): вторая транзакция того же ключа ждёт
// фиксации первой и получает больший seq уже после неё. Транзакции,
// пишущие несколько ключей, должны добавлять их в одном порядке, иначе
// возможна взаимная блокировка (PostgreSQL прервёт одну из транзакций).
func (w *Writer) Enqueue(ctx context.Context, tx pgx.Tx, m Message) (Message, error) {
	if m.Kind == "" {
		m.Kind = KindDomainEvent
	}
	if err := m.validate(); err != nil {
		return Message{}, err
	}
	if m.ID == uuid.Nil {
		id, err := uuid.NewV7()
		if err != nil {
			return Message{}, fmt.Errorf("outbox: идентификатор события: %w", err)
		}
		m.ID = id
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = w.clock.Now()
	}
	m.CreatedAt = m.CreatedAt.UTC()
	if m.Traceparent == "" {
		carrier := propagation.MapCarrier{}
		w.prop.Inject(ctx, carrier)
		m.Traceparent = carrier.Get("traceparent")
	}

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		lockKey(w.table, m.Key)); err != nil {
		return Message{}, fmt.Errorf("outbox: блокировка ключа: %w", err)
	}
	// Без RETURNING: рабочей роли выдан только INSERT, а RETURNING требует
	// права SELECT.
	_, err := tx.Exec(ctx, `
		INSERT INTO `+w.table.ident()+` (id, tenant_id, relation_key, kind, op, priority,
		                     topic, event_type, payload, traceparent, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		m.ID, nullUUID(m.TenantID), m.Key, string(m.Kind), nullString(string(m.Op)), m.Priority,
		nullString(m.Topic), nullString(m.EventType), []byte(m.Payload), nullString(m.Traceparent), m.CreatedAt)
	if err != nil {
		return Message{}, fmt.Errorf("outbox: запись в %s: %w", w.table, err)
	}
	return m, nil
}

// lockKey — ключ консультативной блокировки: таблица и relation_key.
// Хеш 64-битный; совпадение хешей разных ключей лишь заставляет одну
// транзакцию подождать другую.
func lockKey(t Table, key string) string { return "outbox:" + string(t) + ":" + key }

func nullUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func nullString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
