package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Асинхронные команды устройству (FR-19, FR-19a, US-309; C4 L4
// 10h/07-command-api.puml, 10h/08-command-publisher.puml;
// device_runtime.proto, Command). Команда — намерение оператора: она
// хранится в PostgreSQL (runtime.device_commands), а не в хранилище
// состояний связи, утрата которого допустима (10h, «Сквозные артефакты»).
// Ответ на постановку — «принята», а не «применена»: устройство может быть
// офлайн; «применена» — только по подтверждению устройства в топике
// devices/{device_id}/commands/ack.

// CommandKind — вид команды (CommandKind .proto без префикса).
type CommandKind string

// Виды команд. REQUEST_DIAGNOSTICS (FR-16b, Could) и REBOOT перечислены в
// контракте, но обработчика у них нет ни на сервере, ни в прошивке:
// постановка отвечает 422, а не принимает команду, которую никто не
// исполнит.
const (
	CommandSetTelemetryInterval CommandKind = "SET_TELEMETRY_INTERVAL"
	CommandRequestDiagnostics   CommandKind = "REQUEST_DIAGNOSTICS"
	CommandReboot               CommandKind = "REBOOT"
)

// CommandState — состояние команды (CommandState .proto без префикса).
type CommandState string

// Состояния команды.
const (
	// CommandAccepted — сохранена, ещё не передана устройству.
	CommandAccepted CommandState = "ACCEPTED"
	// CommandPublished — брокер принял публикацию для подписанного
	// устройства; это ещё не исполнение (10h/07, ackSemantics).
	CommandPublished CommandState = "PUBLISHED"
	// CommandApplied — устройство подтвердило применение.
	CommandApplied CommandState = "APPLIED"
	// CommandFailed — устройство отклонило команду либо её заменила
	// более новая того же вида (failure_reason).
	CommandFailed CommandState = "FAILED"
	// CommandExpired — не исполнена за CommandTTL.
	CommandExpired CommandState = "EXPIRED"
)

// Pending — команда ждёт доставки или подтверждения.
func (s CommandState) Pending() bool { return s == CommandAccepted || s == CommandPublished }

// CommandTTL — срок жизни команды (10h/08, expiryRule): «установить
// интервал 10 с», доставленная через неделю, применила бы настройку, о
// которой пользователь забыл.
const CommandTTL = 24 * time.Hour

// Интервал передачи показаний (FR-18; 10h/07, SetIntervalInput).
const (
	MinTelemetryIntervalSec = 10
	MaxTelemetryIntervalSec = 3600
)

// Причины отказа команды (failure_reason), которые ставит сервер; отказ
// устройства — его код ошибки из подтверждения.
const (
	// FailureSuperseded — заменена более новой командой того же вида до
	// исполнения: устройство, вернувшееся после простоя, не получает пачку
	// противоречащих друг другу команд (10h/08, expiryRule).
	FailureSuperseded = "SUPERSEDED"
	// FailureNotAcknowledged — передана, но подтверждения за срок нет.
	FailureNotAcknowledged = "NOT_ACKNOWLEDGED"
)

// Отказы постановки команды.
var (
	// ErrUnsupportedKind — вид команды без исполнителя.
	ErrUnsupportedKind = errors.New("команда этого вида не поддерживается")
	// ErrIntervalRange — интервал вне 10–3600 с.
	ErrIntervalRange = errors.New("интервал передачи показаний — от 10 до 3600 с")
	// ErrIdempotencyConflict — тот же ключ идемпотентности с другой
	// командой.
	ErrIdempotencyConflict = errors.New("ключ идемпотентности уже использован для другой команды")
)

// Actor — кто поставил команду (common.v1.Actor).
type Actor struct {
	// Type — USER, PLATFORM_OPERATOR, SYSTEM.
	Type string
	ID   string
}

// Command — команда устройству (Command .proto).
type Command struct {
	ID                   uuid.UUID
	TenantID             uuid.UUID
	DeviceID             uuid.UUID
	Kind                 CommandKind
	State                CommandState
	TelemetryIntervalSec int32
	FailureReason        string
	RequestedBy          Actor
	IdempotencyKey       string
	CreatedAt            time.Time
	// PublishedAt, AppliedAt — нулевые: не было.
	PublishedAt time.Time
	AppliedAt   time.Time
	ExpiresAt   time.Time
}

// ValidateCommand — вид и полезная нагрузка постановки (10h/07,
// SetIntervalInput.Validate).
func ValidateCommand(kind CommandKind, intervalSec int32) error {
	switch kind {
	case CommandSetTelemetryInterval:
		if intervalSec < MinTelemetryIntervalSec || intervalSec > MaxTelemetryIntervalSec {
			return ErrIntervalRange
		}
		return nil
	case CommandRequestDiagnostics, CommandReboot:
		return ErrUnsupportedKind
	}
	return ErrUnsupportedKind
}

// Expire — команда, ждущая доставки или подтверждения дольше срока,
// истекает к моменту now: возвращает изменённую команду и true.
// Переданной, но не подтверждённой — причина NOT_ACKNOWLEDGED.
func (c Command) Expire(now time.Time) (Command, bool) {
	if !c.State.Pending() || now.Before(c.ExpiresAt) {
		return c, false
	}
	if c.State == CommandPublished {
		c.FailureReason = FailureNotAcknowledged
	}
	c.State = CommandExpired
	return c, true
}

// Supersede — более новая команда того же вида заменяет эту (ждущую).
func (c Command) Supersede() Command {
	c.State = CommandFailed
	c.FailureReason = FailureSuperseded
	return c
}

// CommandMessage — тело публикации в devices/{device_id}/commands
// (06-data-contracts.md, раздел 3.4a): устройство о своей организации не
// знает, поэтому её в теле нет (10h/08, topicRule). expires_at — чтобы
// устройство не применяло команду, полученную после срока (часы
// недоверенные: при несинхронизированных часах проверка не выполняется).
type CommandMessage struct {
	CommandID            uuid.UUID   `json:"command_id"`
	Kind                 CommandKind `json:"kind"`
	TelemetryIntervalSec int32       `json:"telemetry_interval_sec,omitempty"`
	ExpiresAt            int64       `json:"expires_at"`
}

// Message — тело публикации команды.
func (c Command) Message() ([]byte, error) {
	return json.Marshal(CommandMessage{CommandID: c.ID, Kind: c.Kind, TelemetryIntervalSec: c.TelemetryIntervalSec,
		ExpiresAt: c.ExpiresAt.UnixMilli()})
}

// AckStatus — результат в подтверждении устройства.
type AckStatus string

// Результаты подтверждения.
const (
	AckApplied AckStatus = "APPLIED"
	AckFailed  AckStatus = "FAILED"
)

// CommandAck — подтверждение устройства в devices/{device_id}/commands/ack
// (06-data-contracts.md, раздел 3.4a; 10h/08, CommandAck).
type CommandAck struct {
	CommandID uuid.UUID `json:"command_id"`
	Status    AckStatus `json:"status"`
	// TelemetryIntervalSec — значение, которое устройство применило
	// (подтверждённое значение карточки, reported_telemetry_interval_sec).
	TelemetryIntervalSec int32 `json:"telemetry_interval_sec,omitempty"`
	// Error — код отказа устройства при FAILED.
	Error string `json:"error,omitempty"`
}

// ParseAck — подтверждение из топика и тела: устройство — из топика (его
// подтвердил ACL брокера), тело — объект подтверждения. Код ошибки
// обрезается до 200 символов: он попадает в ответ API.
func ParseAck(topic string, payload []byte) (uuid.UUID, CommandAck, error) {
	parts := strings.Split(topic, "/")
	if len(parts) != 4 || parts[0] != "devices" || parts[2] != "commands" || parts[3] != "ack" {
		return uuid.Nil, CommandAck{}, fmt.Errorf("топик %q — не подтверждение команды", topic)
	}
	device, err := uuid.Parse(parts[1])
	if err != nil {
		return uuid.Nil, CommandAck{}, errors.New("идентификатор устройства в топике не UUID")
	}
	var a CommandAck
	if len(payload) > 1024 || json.Unmarshal(payload, &a) != nil {
		return uuid.Nil, CommandAck{}, errors.New("тело подтверждения не разбирается")
	}
	if a.CommandID == uuid.Nil || (a.Status != AckApplied && a.Status != AckFailed) {
		return uuid.Nil, CommandAck{}, errors.New("в подтверждении нет команды или результата")
	}
	if r := []rune(a.Error); len(r) > 200 {
		a.Error = string(r[:200])
	}
	return device, a, nil
}

// Apply — команда после подтверждения устройства в момент at. false —
// подтверждение не меняет команду (повтор, команда уже закрыта: истекла
// или заменена).
func (c Command) Apply(a CommandAck, at time.Time) (Command, bool) {
	if !c.State.Pending() {
		return c, false
	}
	switch a.Status {
	case AckApplied:
		c.State = CommandApplied
		c.AppliedAt = at
		if a.TelemetryIntervalSec != 0 {
			c.TelemetryIntervalSec = a.TelemetryIntervalSec
		}
	case AckFailed:
		c.State = CommandFailed
		c.FailureReason = a.Error
		if c.FailureReason == "" {
			c.FailureReason = "DEVICE_REJECTED"
		}
	}
	return c, true
}
