package port

import (
	"context"
	"time"

	"github.com/google/uuid"

	"alveola/internal/notification/domain"
)

// Notifications — входящий порт модуля:
// alveola.notifications.v1.NotificationsService (00-conventions.md,
// раздел 2.2). Объявлены только реализованные методы; остальные RPC
// (журнал доставки, предпочтения, системное уведомление вызовом)
// добавляют задачи, которые их реализуют.
//
// Полный адрес канала порт не возвращает ни одним методом: он хранится
// зашифрованным ключом организации и расшифровывается только адаптером
// канала в момент отправки (ContactChannel.masked_address).
type Notifications interface {
	// AddContactChannel добавляет пользователю контактный канал (FR-28a)
	// в состоянии PENDING и отправляет по нему код подтверждения. Адрес
	// учётной записи (EMAIL) так не добавляется — он заводится модулем
	// сам; канал без подключённого провайдера (SMS до R3, push до
	// R0.8.6) — apperr.Invalid с пояснением; неверный адрес —
	// apperr.Invalid с указателем /address. Тот же адрес уже есть у
	// пользователя — ответ с этим каналом (повтор безопасен), у
	// неподтверждённого код отправляется заново.
	AddContactChannel(ctx context.Context, req AddContactChannelRequest) (AddContactChannelResponse, error)
	// VerifyContactChannel подтверждает канал кодом из сообщения (FR-28a).
	// Канала нет у пользователя — apperr.NotFound; код неверен или
	// просрочен — apperr.Invalid; попытки исчерпаны (5 за 15 минут) —
	// apperr.RateLimited. Подтверждённый канал — ответ как есть.
	VerifyContactChannel(ctx context.Context, req VerifyContactChannelRequest) (VerifyContactChannelResponse, error)
	// ListContactChannels — действующие каналы пользователя (FR-28a):
	// адрес учётной записи (заводится при первом обращении, если его ещё
	// нет) и добавленные им самим; отозванные не перечисляются.
	ListContactChannels(ctx context.Context, req ListContactChannelsRequest) (ListContactChannelsResponse, error)
	// RemoveContactChannel отзывает канал пользователя (FR-28a):
	// доставка по нему прекращается, шифротекст адреса стирается. Канала
	// нет — apperr.NotFound; адрес учётной записи — apperr.Conflict
	// (гарантированный канал, решение Р-6, BR-12).
	RemoveContactChannel(ctx context.Context, req RemoveContactChannelRequest) (RemoveContactChannelResponse, error)
}

// Перечисления, участвующие в запросах и ответах порта.
type (
	Channel            = domain.Channel
	PushProvider       = domain.PushProvider
	VerificationStatus = domain.VerificationStatus
)

// Значения перечислений (каналы — ChannelEmail, ChannelSMS, ChannelPush в
// events.go).
const (
	PushAPNS    = domain.PushAPNS
	PushFCM     = domain.PushFCM
	PushRuStore = domain.PushRuStore
	PushHMS     = domain.PushHMS
	PushWebPush = domain.PushWebPush

	VerificationPending  = domain.StatusPending
	VerificationVerified = domain.StatusVerified
	VerificationRevoked  = domain.StatusRevoked
)

// PageRequest — alveola.common.v1.PageRequest.
type PageRequest struct {
	Cursor string
	// Limit — 0 — по умолчанию 50, не более 200.
	Limit int32
}

// PageResponse — alveola.common.v1.PageResponse.
type PageResponse struct {
	// NextCursor — пусто — страница последняя.
	NextCursor string
}

// ContactChannel — alveola.notifications.v1.ContactChannel.
type ContactChannel struct {
	ChannelID uuid.UUID
	TenantID  uuid.UUID
	UserID    uuid.UUID
	Channel   Channel
	// MaskedAddress — адрес по маске; полного адреса в ответах нет.
	MaskedAddress      string
	VerificationStatus VerificationStatus
	// VerifiedAt — нулевое — не подтверждён.
	VerifiedAt time.Time
	// PushProvider — только у Channel = PUSH.
	PushProvider PushProvider
	// ConsentVersion, ConsentAt — версия и момент принятого согласия;
	// пусто — не требовалось.
	ConsentVersion string
	ConsentAt      time.Time
}

// AddContactChannelRequest — alveola.notifications.v1.AddContactChannelRequest.
// Поле consent_version добавляет R0.8.6 вместе с его обработкой
// (предупреждение о трансграничной передаче у push); idempotency_key не
// перенесён — повтор отсекает идемпотентность Gateway, повтор после неё
// — поиск дубликата по имитовставке адреса.
type AddContactChannelRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	Channel  Channel
	// Address — адрес в открытом виде: только на входе, дальше —
	// шифротекст, имитовставка и маска.
	Address string
	// PushProvider — обязателен при Channel = PUSH и запрещён иначе
	// (FR-27a).
	PushProvider PushProvider
}

// AddContactChannelResponse — alveola.notifications.v1.AddContactChannelResponse.
type AddContactChannelResponse struct {
	Channel ContactChannel
}

// VerifyContactChannelRequest — alveola.notifications.v1.VerifyContactChannelRequest.
// UserID — расширение относительно .proto: подтверждать можно только
// свой канал (x-required-permission self), а сообщение пользователя не
// несёт (у RemoveContactChannelRequest он есть) — расхождение передаётся
// в R0.10.6.
type VerifyContactChannelRequest struct {
	ChannelID        uuid.UUID
	TenantID         uuid.UUID
	UserID           uuid.UUID
	VerificationCode string
}

// VerifyContactChannelResponse — alveola.notifications.v1.VerifyContactChannelResponse.
type VerifyContactChannelResponse struct {
	Channel ContactChannel
}

// ListContactChannelsRequest — alveola.notifications.v1.ListContactChannelsRequest.
type ListContactChannelsRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	Page     PageRequest
}

// ListContactChannelsResponse — alveola.notifications.v1.ListContactChannelsResponse
// (ContactChannelList).
type ListContactChannelsResponse struct {
	Channels []ContactChannel
	Page     PageResponse
}

// RemoveContactChannelRequest — alveola.notifications.v1.RemoveContactChannelRequest.
type RemoveContactChannelRequest struct {
	ChannelID uuid.UUID
	TenantID  uuid.UUID
	UserID    uuid.UUID
}

// RemoveContactChannelResponse — alveola.notifications.v1.RemoveContactChannelResponse.
type RemoveContactChannelResponse struct {
	Removed bool
}
