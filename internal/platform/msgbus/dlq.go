package msgbus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/pg"
)

// FailureClass — класс отказа обработки (06-data-contracts.md, раздел 3.8,
// перечень FailureClass — единый для всех сервисов).
type FailureClass string

// Классы отказа. Значения — как в Avro-схеме DeadLetterEnvelope.
const (
	FailureUnknown               FailureClass = "UNKNOWN"
	FailureSchemaInvalid         FailureClass = "SCHEMA_INVALID"
	FailureDeviceUnknown         FailureClass = "DEVICE_UNKNOWN"
	FailureDeviceUnbound         FailureClass = "DEVICE_UNBOUND"
	FailureDeviceBlocked         FailureClass = "DEVICE_BLOCKED"
	FailureCertRevoked           FailureClass = "CERT_REVOKED"
	FailureCertExpired           FailureClass = "CERT_EXPIRED"
	FailureTenantBlocked         FailureClass = "TENANT_BLOCKED"
	FailureTenantSuspended       FailureClass = "TENANT_SUSPENDED"
	FailureRuleSetUnavailable    FailureClass = "RULE_SET_UNAVAILABLE"
	FailureDownstreamUnavailable FailureClass = "DOWNSTREAM_UNAVAILABLE"
	FailurePersistFailed         FailureClass = "PERSIST_FAILED"
	FailureOther                 FailureClass = "OTHER"
)

// Replayable сообщает, имеет ли смысл переигрывание (13-runbook.md,
// раздел 4.10): отказ зависимости или записи — да, когда причина
// устранена; дефект данных и штатные состояния устройства и организации —
// нет, сообщение вернётся в очередь снова.
func (c FailureClass) Replayable() bool {
	switch c {
	case FailureDownstreamUnavailable, FailureRuleSetUnavailable, FailurePersistFailed:
		return true
	case FailureUnknown, FailureSchemaInvalid, FailureDeviceUnknown, FailureDeviceUnbound,
		FailureDeviceBlocked, FailureCertRevoked, FailureCertExpired, FailureTenantBlocked,
		FailureTenantSuspended, FailureOther:
		return false
	default:
		return false
	}
}

// DefectError — отказ из-за дефекта данных: повтор не поможет, сообщение
// уходит в очередь неразобранных сразу (00-conventions.md, раздел 11.2).
type DefectError struct {
	Class FailureClass
	Err   error
}

func (e *DefectError) Error() string { return string(e.Class) + ": " + e.Err.Error() }

// Unwrap открывает причину.
func (e *DefectError) Unwrap() error { return e.Err }

// Defect помечает ошибку обработчика как дефект данных класса class.
func Defect(class FailureClass, err error) error {
	if err == nil {
		return nil
	}
	return &DefectError{Class: class, Err: err}
}

// Classification — решение по ошибке обработчика.
type Classification struct {
	// Class — класс отказа для очереди неразобранных.
	Class FailureClass
	// Defect — дефект данных: в очередь неразобранных сразу, без
	// повторов. Иначе — временный отказ: повтор с отсрочкой, а в очередь
	// — только когда попытки исчерпаны.
	Defect bool
}

// Classify относит ошибку обработчика к дефекту данных или к временному
// отказу (06-data-contracts.md, раздел 3.8: «дефект данных → DLQ,
// временная недоступность → повтор»):
//
//   - DefectError (Defect, Decode) — дефект своего класса;
//   - apperr.Invalid — содержимое сообщения не прошло проверку: дефект
//     SCHEMA_INVALID;
//   - apperr.Unavailable — недоступна зависимость: временный отказ
//     DOWNSTREAM_UNAVAILABLE;
//   - любая другая ошибка — временный отказ OTHER. Неизвестная ошибка
//     повторяется, а не отбрасывается: ошибочно повторённый дефект
//     дойдёт до очереди после исчерпания попыток, а ошибочно отброшенный
//     временный отказ потерял бы событие.
func Classify(err error) Classification {
	var d *DefectError
	switch {
	case errors.As(err, &d):
		return Classification{Class: d.Class, Defect: true}
	case apperr.Is(err, apperr.Invalid):
		return Classification{Class: FailureSchemaInvalid, Defect: true}
	case apperr.Is(err, apperr.Unavailable):
		return Classification{Class: FailureDownstreamUnavailable}
	default:
		return Classification{Class: FailureOther}
	}
}

// Decode разбирает тело события в T. Тело, которое не разбирается, —
// дефект данных SCHEMA_INVALID: повторный разбор того же тела не
// поможет.
func Decode[T any](e Event) (T, error) {
	var v T
	if err := json.Unmarshal(e.Payload, &v); err != nil {
		return v, Defect(FailureSchemaInvalid, fmt.Errorf("тело %s не разбирается: %w", e.Type, err))
	}
	return v, nil
}

// DeadLetter — неразобранное сообщение: поля DeadLetterEnvelope
// (06-data-contracts.md, раздел 3.8) и организация.
type DeadLetter struct {
	// ID — первичный ключ строки; пустой — UUIDv7. Шина задаёт его
	// детерминированно (DeadLetterID), и повторная запись того же отказа
	// не создаёт второй строки.
	ID uuid.UUID
	// TenantID — организация; uuid.Nil — не определена (И-7).
	TenantID          uuid.UUID
	OriginalTopic     string
	OriginalPartition int32
	OriginalOffset    int64
	OriginalKey       []byte
	// OriginalPayload — тело в открытом виде; в таблицу пишется
	// шифротекстом.
	OriginalPayload []byte
	// OriginalHeaders — конверт исходного сообщения (event_id, event_type,
	// tenant_id, traceparent).
	OriginalHeaders map[string]string
	FailureClass    FailureClass
	// FailureMessage — текст для человека без персональных данных и
	// значений телеметрии.
	FailureMessage string
	Replayable     bool
	ConsumerGroup  string
	// FailedAt — момент отказа; нулевой — часы хранилища.
	FailedAt   time.Time
	RetryCount int
}

// DLQTopic — имя очереди неразобранных по имени входного топика
// (06-data-contracts.md, раздел 3.8): telemetry.raw.v1 →
// telemetry.raw.dlq.v1. Имя выводится из входного топика, а не задаётся
// одно на всех: иначе топик для переигрывания пришлось бы узнавать разбором
// каждой записи (C4 L4 10b/11-dlq-producer.puml).
func DLQTopic(topic string) string {
	if i := strings.LastIndexByte(topic, '.'); i >= 0 && isVersion(topic[i+1:]) {
		return topic[:i] + ".dlq" + topic[i:]
	}
	return topic + ".dlq"
}

func isVersion(s string) bool {
	if len(s) < 2 || s[0] != 'v' {
		return false
	}
	for _, c := range s[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// NoDLQ сообщает, что у топика нет очереди неразобранных по контракту
// (06-data-contracts.md, раздел 3.8): потеря отдельного признака живости
// безвредна, а очередь для потока такой частоты сама стала бы нагрузкой.
func NoDLQ(topic string) bool { return topic == "device.heartbeat.v1" }

// DeadLetterSink — очередь неразобранных сообщений (C4 L4
// 10b/11-dlq-producer.puml): на R0–R1 — таблица platform.failed_messages
// (FailedMessages), на R2 — топик <топик>.dlq.vN (kafka.Bus, R2.2.4). Одна
// абстракция на оба релиза: требование NFR-REL-2 и тест-кейс
// TC-NFR-REL2-01 те же.
//
// Ошибка Put означает, что сообщение НЕ сохранено, и вызывающий не должен
// считать его обработанным: обработка ключа останавливается до
// восстановления очереди (10b/11, ErrDLQUnavailable), а не продолжается
// с потерей сообщения.
type DeadLetterSink interface {
	Put(ctx context.Context, d DeadLetter) error
}

// DeadLetterID — детерминированный идентификатор отказа потребителя на
// событии: повторная запись того же отказа (повтор задания после сбоя
// между записью и отметкой) попадает в ту же строку.
func DeadLetterID(consumer string, eventID uuid.UUID) uuid.UUID {
	return uuid.NewSHA1(deadLetterNamespace, []byte(consumer+":"+eventID.String()))
}

// deadLetterNamespace — пространство имён UUIDv5 идентификаторов отказов.
var deadLetterNamespace = uuid.MustParse("6f1c7a52-9d0e-4a7b-8f43-2e0c9b6d1a35")

// maxFailureMessage — предел длины failure_message в символах.
const maxFailureMessage = 1000

// TrimFailureMessage ограничивает failure_message пределом в символах.
func TrimFailureMessage(msg string) string {
	if utf8.RuneCountInString(msg) > maxFailureMessage {
		return string([]rune(msg)[:maxFailureMessage])
	}
	return msg
}

// FailedMessages — DeadLetterSink поверх таблицы platform.failed_messages
// (строка И-7 tenant-isolation.md).
type FailedMessages struct {
	pool     *pg.Pool
	cipher   *crypto.Cipher
	clock    clock.Clock
	messages metric.Int64Counter
}

// NewFailedMessages возвращает хранилище неразобранных сообщений.
// Полезная нагрузка шифруется cipher (ключ crypto.master_key).
func NewFailedMessages(pool *pg.Pool, cipher *crypto.Cipher, clk clock.Clock, mp metric.MeterProvider) (*FailedMessages, error) {
	if cipher == nil {
		return nil, errors.New("msgbus: очередь неразобранных без шифрования не создаётся (И-7)")
	}
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	// dlq_messages_total из 13-runbook.md, раздел 4.10, с префиксом
	// alveola_ (00-conventions.md, раздел 13). Метки ограничены перечнями:
	// топики, потребители и классы заданы кодом и контрактом.
	messages, err := mp.Meter("alveola/internal/platform/msgbus").Int64Counter("alveola_dlq_messages",
		metric.WithDescription("Сообщения, записанные в очередь неразобранных"))
	if err != nil {
		return nil, err
	}
	return &FailedMessages{pool: pool, cipher: cipher, clock: clk, messages: messages}, nil
}

// Put записывает неразобранное сообщение. Повторная запись с тем же ID —
// без ошибки и без второй строки.
func (f *FailedMessages) Put(ctx context.Context, d DeadLetter) error {
	if d.ID == uuid.Nil {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("msgbus: идентификатор отказа: %w", err)
		}
		d.ID = id
	}
	if d.FailedAt.IsZero() {
		d.FailedAt = f.clock.Now()
	}
	if d.FailureClass == "" {
		d.FailureClass = FailureUnknown
	}
	if d.OriginalHeaders == nil {
		d.OriginalHeaders = map[string]string{}
	}
	headers, err := json.Marshal(d.OriginalHeaders)
	if err != nil {
		return fmt.Errorf("msgbus: заголовки неразобранного сообщения: %w", err)
	}
	// Связанные данные — идентификатор строки: шифротекст, перенесённый в
	// другую строку, не расшифруется.
	payload, err := f.cipher.Seal(d.OriginalPayload, d.ID[:])
	if err != nil {
		return err
	}
	var tenant *uuid.UUID
	if d.TenantID != uuid.Nil {
		tenant = &d.TenantID
	}
	msg := TrimFailureMessage(d.FailureMessage)

	// И-7 tenant-isolation.md: запись в очередь неразобранных сообщений,
	// организация которых может быть не определена.
	var inserted int64
	err = f.pool.InSystemTx(ctx, pg.RoleDLQWriter, func(tx pgx.Tx) error {
		// ON CONFLICT DO NOTHING без указания колонок: с указанием
		// ((id)) PostgreSQL требует права SELECT на колонку, а роли записи
		// чтение не выдано. Единственное ограничение уникальности таблицы —
		// первичный ключ, так что смысл тот же.
		tag, err := tx.Exec(ctx, `
			INSERT INTO platform.failed_messages (id, tenant_id, original_topic, original_partition,
			    original_offset, original_key, original_payload, original_headers, failure_class,
			    failure_message, replayable, consumer_group, failed_at, retry_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
			ON CONFLICT DO NOTHING`,
			d.ID, tenant, d.OriginalTopic, d.OriginalPartition, d.OriginalOffset, d.OriginalKey,
			payload, headers, string(d.FailureClass), msg, d.Replayable, d.ConsumerGroup,
			d.FailedAt.UTC(), d.RetryCount)
		inserted = tag.RowsAffected()
		return err
	})
	if err != nil {
		return fmt.Errorf("msgbus: запись в platform.failed_messages: %w", err)
	}
	// Считается отказ, а не попытка записи: при очереди на Kafka строка
	// пишется заново, когда не удалась запись в топик (R2.2.4).
	if inserted > 0 {
		f.messages.Add(ctx, 1, metric.WithAttributes(
			attribute.String("topic", d.OriginalTopic),
			attribute.String("consumer", d.ConsumerGroup),
			attribute.String("failure_class", string(d.FailureClass)),
		))
	}
	return nil
}

// Purge удаляет сообщения старше срока хранения (14 суток, И-7) и
// возвращает их число. Срок задан в функции базы
// platform.purge_failed_messages: роль записи права DELETE не имеет.
func (f *FailedMessages) Purge(ctx context.Context) (int64, error) {
	var n int64
	// И-7 tenant-isolation.md: удаление по сроку хранения.
	err := f.pool.InSystemTx(ctx, pg.RoleDLQWriter, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT platform.purge_failed_messages()`).Scan(&n)
	})
	if err != nil {
		return 0, fmt.Errorf("msgbus: очистка platform.failed_messages: %w", err)
	}
	return n, nil
}

// FailureCount — отказы одного класса: число и последний момент.
type FailureCount struct {
	Class      FailureClass
	Count      int
	LastFailed time.Time
}

// Recent — отказы обработки сообщений с ключом из keys начиная с since,
// по классам, последние первыми, не больше limit классов (консоль
// поддержки, FR-34a; R1.4.4). Роль alveola_dlq_reader (И-11) читает
// только ключ, топик, класс и момент — ни полезную нагрузку, ни текст
// ошибки: оператор видит, ЧТО отказывало и когда, но не показания.
func (f *FailedMessages) Recent(ctx context.Context, keys [][]byte, since time.Time, limit int) ([]FailureCount, error) {
	var out []FailureCount
	// И-11 tenant-isolation.md: классы отказов по ключу сообщения.
	err := f.pool.InSystemTx(ctx, pg.RoleDLQReader, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT failure_class, count(*), max(failed_at)
			FROM platform.failed_messages
			WHERE original_key = ANY ($1) AND failed_at >= $2
			GROUP BY failure_class
			ORDER BY max(failed_at) DESC
			LIMIT $3`, keys, since.UTC(), limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (FailureCount, error) {
			var (
				c     FailureCount
				class string
			)
			if err := row.Scan(&class, &c.Count, &c.LastFailed); err != nil {
				return FailureCount{}, err
			}
			c.Class, c.LastFailed = FailureClass(class), c.LastFailed.UTC()
			return c, nil
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("msgbus: отказы обработки по ключу: %w", err)
	}
	return out, nil
}

// Проверка на этапе компиляции.
var _ DeadLetterSink = (*FailedMessages)(nil)
