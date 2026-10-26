package msgbus

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Event — событие в конверте 06-data-contracts.md, раздел 3.0. Тело —
// JSON с полями Avro-схемы топика (00-conventions.md, раздел 11.1); тип
// тела объявляет модуль-производитель в своём port/events.go.
type Event struct {
	// ID — event_id (UUIDv7); пустой при публикации — присваивается
	// шиной. По нему потребитель отсекает повтор.
	ID uuid.UUID
	// Topic — топик, например "alerts.events.v1".
	Topic string
	// Type — event_type, например "alveola.alert.v1.AlertTriggered".
	Type string
	// TenantID — организация; uuid.Nil — событие без организации
	// (непривязанное устройство).
	TenantID uuid.UUID
	// Key — ключ партиционирования: порядок доставки сохраняется только
	// для событий с одинаковым ключом. Формируется PartitionKey; для
	// alerts.events — alert_id (06-data-contracts.md, раздел 3).
	Key string
	// Payload — тело события.
	Payload json.RawMessage
	// OccurredAt — момент события; пустой при публикации — часы шины.
	OccurredAt time.Time
	// Traceparent — W3C Trace Context; пустой при публикации — из спана
	// в ctx. Обработчик получает ctx с этим контекстом: трасса проходит
	// через асинхронную границу (13a-technology-stack.md, раздел 7).
	Traceparent string
}

// PartitionKey — ключ партиционирования «организация + устройство»
// (NFR-SCAL-1; 00-conventions.md, раздел 11.1): "tenant_id:device_id",
// для события без устройства — "tenant_id".
func PartitionKey(tenantID, deviceID uuid.UUID) string {
	if deviceID == uuid.Nil {
		return tenantID.String()
	}
	return tenantID.String() + ":" + deviceID.String()
}

// Publisher — публикация события. Только в транзакции tx доменного
// изменения (00-conventions.md, раздел 11.2): событие записывается в
// outbox модуля и уходит подписчикам после фиксации tx. Прямой вызов
// потребителя из обработчика запрещён.
type Publisher interface {
	Publish(ctx context.Context, tx pgx.Tx, e Event) error
}

// Handler — обработчик события подписчиком. Возврат nil — событие
// обработано; ошибка — повтор с отсрочкой. Обработчик обязан быть
// идемпотентным по эффекту: шина отсекает повторы по event_id, но
// падение процесса между эффектом обработчика и отметкой доставки даёт
// повтор (at-least-once, 13a-technology-stack.md, раздел 5).
type Handler func(ctx context.Context, e Event) error

// Subscription — подписка потребителя на топик.
type Subscription struct {
	// Topic — топик.
	Topic string
	// Consumer — имя потребителя: модуль и назначение
	// ("notification.alerts"). Аналог группы потребителей Kafka: у
	// каждого имени свой порядок, свой учёт доставок и своя очередь
	// неразобранных (consumer_group в DeadLetterEnvelope). Одно имя — одна
	// подписка.
	Consumer string
	// Handler — обработчик.
	Handler Handler
	// Broadcast — событие обрабатывает каждая реплика процесса, а не одна
	// на имя потребителя: сброс процессных кэшей (контекст организации
	// Gateway — EN-R2.2b, R2.2.2). Шина Kafka читает топик без группы
	// потребителей с конца на каждой реплике: пропущенное до запуска
	// реплики событие ей не нужно — её кэш пуст. Учёта доставок нет
	// (у каждой реплики своя), обработчик идемпотентен по эффекту.
	// Внутрипроцессная шина R0–R1 реплик не различает и доставляет такое
	// событие один раз, как обычное.
	Broadcast bool
}

// Subscriber — регистрация подписок. Подписки регистрируются при сборке
// приложения, до запуска шины.
type Subscriber interface {
	Subscribe(s Subscription) error
}

// consumerName — допустимое имя потребителя: строчные латинские буквы,
// цифры, точка, дефис и подчёркивание. Имя попадает в метки журнала и
// в platform.failed_messages.consumer_group.
var consumerName = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,99}$`)

// Ошибки подписки.
var (
	ErrInvalidSubscription = errors.New("msgbus: у подписки обязательны топик, имя потребителя и обработчик")
	ErrDuplicateConsumer   = errors.New("msgbus: потребитель с таким именем уже подписан")
)

// Validate проверяет подписку.
func (s Subscription) Validate() error {
	if s.Topic == "" || s.Handler == nil || !consumerName.MatchString(s.Consumer) {
		return ErrInvalidSubscription
	}
	return nil
}
