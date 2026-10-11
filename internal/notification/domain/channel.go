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
