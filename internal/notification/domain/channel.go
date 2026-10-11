package domain

import (
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Ошибки контактных каналов.
var (
	// ErrChannelNotFound — канала нет у пользователя в организации
	// контекста (или он отозван): чужой и несуществующий неразличимы
	// (FR-51).
	ErrChannelNotFound = errors.New("notification: контактный канал не найден")
	// ErrChannelExists — у пользователя уже есть действующий канал с тем
	// же адресом (поиск по имитовставке, 06-data-contracts.md, раздел 4.1).
	ErrChannelExists = errors.New("notification: такой контактный канал уже есть")
	// ErrAccountEmailChannel — адрес учётной записи не удаляется: это
	// гарантированный канал оповещений (решение Р-6, BR-12).
	ErrAccountEmailChannel = errors.New("notification: адрес учётной записи не удаляется")
	// ErrLastCriticalChannel — канал — последний подтверждённый канал
	// доставки критических оповещений пользователя (FR-28b, R1.6.3).
	ErrLastCriticalChannel = errors.New("notification: последний подтверждённый канал доставки критических оповещений")
)

// PushProvider — провайдер доставки push (FR-27a); значения —
// alveola.common.v1.PushProvider без префикса и
// CONTACT_CHANNELS.push_provider.
type PushProvider string

// Провайдеры push.
const (
	PushAPNS    PushProvider = "APNS"
	PushFCM     PushProvider = "FCM"
	PushRuStore PushProvider = "RUSTORE"
	PushHMS     PushProvider = "HMS"
	PushWebPush PushProvider = "WEBPUSH"
)

// VerificationStatus — состояние подтверждения канала
// (alveola.notifications.v1.VerificationStatus без префикса).
type VerificationStatus string

// Состояния подтверждения канала (10d/13, VerificationStatus): доставка
// идёт ТОЛЬКО на подтверждённый.
const (
	StatusPending  VerificationStatus = "PENDING"
	StatusVerified VerificationStatus = "VERIFIED"
	StatusRevoked  VerificationStatus = "REVOKED"
)

// ContactChannel — контактный канал пользователя (строка
// notifications.contact_channels; 10d/13, ContactChannel). Адрес — тремя
// производными: шифротекст (для отправки), имитовставка (для поиска
// дубликатов), маска (для отображения и журнала); открытого адреса в
// структуре нет.
type ContactChannel struct {
	ID       uuid.UUID
	TenantID uuid.UUID
	UserID   uuid.UUID
	Channel  Channel
	// PushProvider — только у Channel = PUSH.
	PushProvider      PushProvider
	AddressCiphertext []byte
	AddressMAC        []byte
	MaskedAddress     string
	Status            VerificationStatus
	// ConsentVersion, ConsentAt — версия и момент принятого согласия
	// (предупреждения о трансграничной передаче у push, R0.8.6); пусто —
	// не требовалось.
	ConsentVersion string
	ConsentAt      time.Time
	VerifiedAt     time.Time // нулевое — не подтверждён
	RevokedAt      time.Time // нулевое — действует
}

// Active — канал не отозван.
func (c ContactChannel) Active() bool { return c.Status != StatusRevoked }

// AccountEmail — канал — адрес учётной записи: заведён модулем по
// участнику организации, а не пользователем через API.
func (c ContactChannel) AccountEmail() bool { return c.Channel == ChannelEmail }

// DeliversCritical — канал доставляет пользователю критические оповещения
// (FR-28b): подтверждённый действующий канал. Доставка идёт только на
// подтверждённые (10d/13), а до выбора каналов пользователем (R1.6.4)
// критическое оповещение уходит по каждому из них: адресу учётной записи
// и каждой подтверждённой подписке push (R0.8.6).
func (c ContactChannel) DeliversCritical() bool { return c.Status == StatusVerified }

// CheckRemoval — можно ли удалить канал id пользователя, действующие
// каналы которого — channels (FR-28a, FR-28b; US-610). Канала нет среди
// действующих — ErrChannelNotFound; адрес учётной записи —
// ErrAccountEmailChannel (решение Р-6); подтверждённый канал, после
// удаления которого у пользователя не останется ни одного канала доставки
// критических оповещений, — ErrLastCriticalChannel: иначе пользователь
// остался бы без гарантированного канала (BR-12). Неподтверждённый канал
// критических оповещений не доставляет — его удаление ничего не меняет и
// разрешено всегда.
func CheckRemoval(channels []ContactChannel, id uuid.UUID) error {
	var (
		target *ContactChannel
		others int
	)
	for i := range channels {
		switch {
		case channels[i].ID == id:
			target = &channels[i]
		case channels[i].Active() && channels[i].DeliversCritical():
			others++
		}
	}
	switch {
	case target == nil || !target.Active():
		return ErrChannelNotFound
	case target.AccountEmail():
		return ErrAccountEmailChannel
	case target.DeliversCritical() && others == 0:
		return ErrLastCriticalChannel
	default:
		return nil
	}
}

// Revoke отзывает канал в момент at: доставка по нему прекращается,
// шифротекст адреса стирается (адрес больше не нужен ни для отправки, ни
// для чего-либо ещё — минимизация персональных данных, 152-ФЗ). Маска и
// имитовставка остаются: на строку ссылается журнал доставки.
func (c *ContactChannel) Revoke(at time.Time) {
	c.Status = StatusRevoked
	c.RevokedAt = at
	c.AddressCiphertext = []byte{}
}

// Verify подтверждает канал в момент at.
func (c *ContactChannel) Verify(at time.Time) {
	c.Status = StatusVerified
	c.VerifiedAt = at
}

// NormalizeEmail — адрес электронной почты в каноническом виде для
// имитовставки и сравнения: без пробелов по краям, в нижнем регистре
// (адреса участников хранятся в нижнем регистре, tenants.users).
func NormalizeEmail(address string) string { return strings.ToLower(strings.TrimSpace(address)) }
