// Package audit — журнал административных действий сотрудников
// платформы (FR-35, NFR-AUD-1; C4 L4 10j/06-audit-writer.puml).
//
// Здесь объявлены запись журнала, исходящие порты Repository (только
// добавление; реализация — internal/admin/adapter/repo.AuditRepo) и Reader
// (чтение ролью alveola_audit_reader — repo.AuditReader), Writer —
// двухфазная запись с шифрованием персональных данных ключом организации
// (R1.4.2) — и QueryService — чтение журнала сотрудником платформы.
// Методов изменения и удаления нет и не будет, а таблица audit.audit_log
// запрещает их правами и триггером.
//
// Пишет журнал только модуль admin — точка входа консоли поддержки
// (06-data-contracts.md, раздел 4.2). Действия пользователей
// организаций и автоматики попадают в журнал действий организации
// (ACTIVITY_LOG) через outbox владельца данных (R2.7.1).
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// ErrInvalidEntry — запись нарушает правила журнала.
var ErrInvalidEntry = errors.New("audit: недопустимая запись журнала")

// ActorType — тип субъекта действия; значения — alveola.common.v1.ActorType
// без префикса (00-conventions.md, раздел 6).
type ActorType string

// Типы субъекта.
const (
	ActorPlatformOperator ActorType = "PLATFORM_OPERATOR"
	ActorUser             ActorType = "USER"
	ActorSystem           ActorType = "SYSTEM"
)

// Actor — кто выполнил действие. ID принадлежит пространству своего
// типа: идентификатор оператора платформы, пользователя организации или
// имя задания автоматики (ttl-cleanup).
type Actor struct {
	Type ActorType
	ID   string
}

// Phase — фаза записи; значения — alveola.admin.v1.ActionPhase без
// префикса.
type Phase string

// Фазы записи. Длительная операция пишется двумя записями (BEGIN и
// COMPLETE), связанными CorrelationID: завершение — вторая запись, а не
// изменение первой.
const (
	PhaseSingle   Phase = "SINGLE"
	PhaseBegin    Phase = "BEGIN"
	PhaseComplete Phase = "COMPLETE"
)

// Outcome — исход действия; значения — alveola.admin.v1.ActionOutcome
// без префикса. Пусто у записи BEGIN.
type Outcome string

// Исходы действия.
const (
	OutcomeSucceeded Outcome = "SUCCEEDED"
	OutcomeFailed    Outcome = "FAILED"
)

// Entry — запись журнала (поля AUDIT_LOG, 06-data-contracts.md, раздел 4.1).
type Entry struct {
	AuditID uuid.UUID
	// TenantID — организация; uuid.Nil — действие уровня платформы
	// (запись видна только роли чтения журнала, И-9).
	TenantID uuid.UUID
	// TenantNameCiphertext — название организации на момент действия,
	// зашифрованное ключом организации.
	TenantNameCiphertext []byte
	Actor                Actor
	// Action — alveola.admin.v1.AdminAction без префикса: TENANT_BLOCKED.
	Action     string
	TargetType string
	TargetID   string
	// ReasonCode — код основания из закрытого перечня; свободного текста
	// в журнале нет.
	ReasonCode string
	// BeforeStateCiphertext, AfterStateCiphertext — состояние объекта до
	// и после действия, зашифрованное ключом организации (конверт JSON).
	BeforeStateCiphertext json.RawMessage
	AfterStateCiphertext  json.RawMessage
	Phase                 Phase
	CorrelationID         uuid.UUID
	Outcome               Outcome
	OccurredAt            time.Time
}

// Validate проверяет правила журнала до обращения к базе — те же, что
// ограничения CHECK таблицы, но с понятным сообщением.
func (e Entry) Validate() error {
	var problems []string
	if e.AuditID == uuid.Nil {
		problems = append(problems, "нет audit_id")
	}
	switch e.Actor.Type {
	case ActorPlatformOperator, ActorUser, ActorSystem:
	default:
		problems = append(problems, fmt.Sprintf("неизвестный тип субъекта %q", e.Actor.Type))
	}
	if e.Actor.ID == "" {
		problems = append(problems, "нет идентификатора субъекта")
	}
	if e.Action == "" || e.TargetType == "" || e.TargetID == "" || e.ReasonCode == "" {
		problems = append(problems, "action, target_type, target_id и reason_code обязательны")
	}
	switch e.Phase {
	case PhaseBegin:
		if e.Outcome != "" {
			problems = append(problems, "у записи начала исхода ещё нет")
		}
	case PhaseSingle, PhaseComplete:
		if e.Outcome != OutcomeSucceeded && e.Outcome != OutcomeFailed {
			problems = append(problems, fmt.Sprintf("недопустимый исход %q", e.Outcome))
		}
	default:
		problems = append(problems, fmt.Sprintf("неизвестная фаза %q", e.Phase))
	}
	if e.Phase != PhaseSingle && e.CorrelationID == uuid.Nil {
		problems = append(problems, "двухфазная запись без correlation_id")
	}
	if e.OccurredAt.IsZero() {
		problems = append(problems, "нет времени действия")
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: %v", ErrInvalidEntry, problems)
	}
	return nil
}

// Repository — исходящий порт журнала: только добавление
// (10j/08-audit-repository.puml).
type Repository interface {
	Append(ctx context.Context, e Entry) error
}
