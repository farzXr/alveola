package domain

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Ошибки настройки push организации (R2.7.3, EN-R2.7c).
var (
	// ErrPushNotEnabled — владелец организации ещё не включал push, а
	// действующих push-каналов в организации нет: первая подписка ждёт
	// предупреждения владельцу (08, раздел 5.7, мера 3).
	ErrPushNotEnabled = errors.New("notification: push в организации не включён владельцем")
	// ErrPushDisabled — владелец выключил push в организации.
	ErrPushDisabled = errors.New("notification: push в организации выключен владельцем")
)

// PushPolicy — настройка push организации (строка
// notifications.push_policies; R2.7.3, EN-R2.7c): включил ли владелец
// push и какую версию предупреждения владельцу он принял.
type PushPolicy struct {
	TenantID uuid.UUID
	Enabled  bool
	// OwnerNoticeVersion — версия предупреждения владельцу, принятая при
	// последнем включении; пусто — push ни разу не включался.
	OwnerNoticeVersion string
	ChangedBy          uuid.UUID
	ChangedAt          time.Time
}

// PushAllowed — разрешено ли участникам организации подключать push:
// настройка есть (p != nil) — её значение; настройки нет — только если в
// организации уже есть подтверждённые push-каналы (hasPush): подписки,
// оформленные до появления выключателя (R0.8.6), продолжают работать, а
// первая подписка в организации без них ждёт владельца. Отказ —
// ErrPushNotEnabled либо ErrPushDisabled.
func PushAllowed(p *PushPolicy, hasPush bool) error {
	switch {
	case p == nil && hasPush:
		return nil
	case p == nil:
		return ErrPushNotEnabled
	case p.Enabled:
		return nil
	default:
		return ErrPushDisabled
	}
}
