package outbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Kind — вид записи (06-data-contracts.md, раздел 4.1.2, колонка kind).
type Kind string

// Виды записей.
const (
	// KindDomainEvent — доменное событие для шины (platform/msgbus).
	KindDomainEvent Kind = "DOMAIN_EVENT"
	// KindRelation — отношение для движка авторизации (authorization-model.md,
	// раздел 4). На R0 движка нет — авторизация библиотекой читает таблицы
	// модулей, — и записи этого вида появятся вместе с ним (R1).
	KindRelation Kind = "RELATION"
)

// Op — операция над отношением (колонка op); у доменных событий пуста.
type Op string

// Операции над отношением.
const (
	OpWrite  Op = "WRITE"
	OpDelete Op = "DELETE"
)

// Message — запись исходящей таблицы. Поля до Payload включительно
// задаёт производитель; Traceparent, ID и CreatedAt Writer заполняет
// сам, если они пусты; Seq и Attempts заполняет только публикатор при
// чтении.
type Message struct {
	// ID — event_id конверта (06-data-contracts.md, раздел 3.0), UUIDv7.
	ID uuid.UUID
	// TenantID — организация. uuid.Nil — NULL: допустимо только в
	// таблице, созданной с tenant_nullable (devices.outbox — события
	// непривязанного устройства).
	TenantID uuid.UUID
	// Key — relation_key: область упорядочивания. Для доменного события —
	// ключ партиционирования «tenant_id:device_id» либо ключ агрегата
	// (alert_id для alerts.events), для отношения — ключ кортежа.
	Key string
	// Kind — вид записи; пустой — KindDomainEvent.
	Kind Kind
	// Op — операция; только для KindRelation.
	Op Op
	// Priority — порядок между РАЗНЫМИ ключами: большее значение
	// публикуется раньше (отзыв прав раньше выдачи). Внутри ключа порядок
	// задаёт только Seq.
	Priority int16
	// Topic — топик (06-data-contracts.md, раздел 3), например
	// "alerts.events.v1". Обязателен для доменного события.
	Topic string
	// EventType — тип события, например "alveola.alert.v1.AlertTriggered".
	// Обязателен для доменного события.
	EventType string
	// Payload — тело события в JSON; поля — snake_case, как в Avro-схеме
	// (00-conventions.md, раздел 11.1).
	Payload json.RawMessage
	// Traceparent — W3C Trace Context; пустой — из спана в ctx.
	Traceparent string
	// CreatedAt — момент события (occurred_at); нулевой — часы Writer.
	CreatedAt time.Time

	// Seq — номер записи; порядок внутри Key.
	Seq int64
	// Attempts — сколько раз запись бралась в аренду, включая текущую.
	Attempts int
}

// Ошибки проверки записи. Это дефекты вызывающего кода, а не данных
// пользователя: запись не попадает в таблицу, транзакция вызывающего
// откатывается его же обработкой ошибки.
var (
	ErrEmptyKey     = errors.New("outbox: пустой relation_key")
	ErrInvalidKind  = errors.New("outbox: неизвестный вид записи")
	ErrInvalidOp    = errors.New("outbox: операция задаётся только у отношения и только WRITE или DELETE")
	ErrMissingTopic = errors.New("outbox: у доменного события обязательны топик и тип")
	ErrInvalidJSON  = errors.New("outbox: тело записи — не JSON")
)

// validate проверяет запись до вставки: ограничения CHECK таблицы
// отвергли бы её тоже, но позже и с менее понятной ошибкой.
func (m Message) validate() error {
	if m.Key == "" {
		return ErrEmptyKey
	}
	switch m.Kind {
	case KindDomainEvent:
		if m.Op != "" {
			return ErrInvalidOp
		}
		if m.Topic == "" || m.EventType == "" {
			return ErrMissingTopic
		}
	case KindRelation:
		if m.Op != OpWrite && m.Op != OpDelete {
			return ErrInvalidOp
		}
	default:
		return fmt.Errorf("%w: %q", ErrInvalidKind, m.Kind)
	}
	if !json.Valid(m.Payload) {
		return ErrInvalidJSON
	}
	return nil
}

// Table — исходящая таблица схемы-производителя: Table("rules") —
// rules.outbox. Значение — имя схемы, таблица всегда называется outbox.
type Table string

// schemaName — допустимое имя схемы: строчные латинские буквы, цифры и
// подчёркивание, как у всех схем комплекта (00-conventions.md, раздел
// 10.1). Имя вставляется в текст запроса как идентификатор, поэтому
// проверяется при создании Writer и Publisher.
var schemaName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// ErrInvalidTable — имя схемы не годится для исходящей таблицы.
var ErrInvalidTable = errors.New("outbox: недопустимое имя схемы")

func (t Table) validate() error {
	if !schemaName.MatchString(string(t)) {
		return fmt.Errorf("%w: %q", ErrInvalidTable, string(t))
	}
	return nil
}

// String — полное имя таблицы: rules.outbox.
func (t Table) String() string { return string(t) + ".outbox" }

// ident — экранированное имя для текста запроса.
func (t Table) ident() string { return pgx.Identifier{string(t), "outbox"}.Sanitize() }
