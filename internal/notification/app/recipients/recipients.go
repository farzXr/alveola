// Package recipients — отбор адресатов оповещения о тревоге (C4 L4
// 10d/02-recipient-selector.puml; FR-28, FR-58).
//
// Объём R0: площадок нет (R1.3), все роли — уровня организации, и
// адресаты тревоги — все активные участники организации (FR-28: каналы
// настраивает пользователь любой роли; SA/10-role-policy.md — у
// Наблюдателя «настройка своих каналов связи»). Отбор по области действия
// роли площадки (обратный запрос LookupSubjects к движку прав, scopeFilter
// 10d/02) — с площадками, R1.3.
//
// Каналы каждого адресата — адрес его учётной записи (гарантированный
// канал, решение Р-6): Selector заводит его, если его ещё нет
// (channels.Manager.SyncAccountEmail); адрес берётся из перечня
// участников модуля tenant, а не хранится здесь (10d/02, Recipient:
// «Email берётся из профиля IdP»). Плюс подтверждённые push-подписки
// (R0.8.6): дополнительный канал — добавив подписку, пользователь выбрал
// его (FR-28); предпочтения каналов и выбор провайдера без трансграничной
// передачи (RuStore, NFR-COMPL-2) — когда провайдеров станет больше одного
// (R2).
package recipients

import (
	"context"

	"github.com/google/uuid"

	"alveola/internal/notification/domain"
	tenantport "alveola/internal/tenant/port"
)

// Members — участники организации (порт модуля tenant).
type Members interface {
	ListMembers(ctx context.Context, req tenantport.ListMembersRequest) (tenantport.ListMembersResponse, error)
}

// Channels — контактные каналы (*channels.Manager).
type Channels interface {
	SyncAccountEmail(ctx context.Context, tenantID, userID uuid.UUID, email string) (domain.ContactChannel, error)
	// VerifiedChannels — подтверждённые каналы пользователя вида channel
	// (R0.8.6: push-подписки).
	VerifiedChannels(ctx context.Context, tenantID, userID uuid.UUID, channel domain.Channel) ([]domain.ContactChannel, error)
}

// Recipient — адресат: пользователь и его каналы доставки (10d/02,
// Recipient).
type Recipient struct {
	UserID   uuid.UUID
	Channels []domain.ContactChannel
}

// membersPage — размер страницы перечня участников.
const membersPage = 200

// Selector — отбор адресатов (10d/02, Selector).
type Selector struct {
	members  Members
	channels Channels
}

// New собирает отбор адресатов.
func New(members Members, channels Channels) *Selector {
	return &Selector{members: members, channels: channels}
}

// Select — адресаты тревоги a: активные участники организации с адресом
// учётной записи, у каждого — канал EMAIL. Приглашённые (ещё не
// принявшие приглашение) и исключённые оповещений не получают. Отказ
// перечня участников — ошибка: оповещение не рассылается ни всем, ни
// никому, событие повторяется (10d/02, failClosedRule).
func (s *Selector) Select(ctx context.Context, a domain.AlertRef) ([]Recipient, error) {
	var out []Recipient
	cursor := ""
	for {
		resp, err := s.members.ListMembers(ctx, tenantport.ListMembersRequest{
			TenantID: a.TenantID, Cursor: cursor, Limit: membersPage})
		if err != nil {
			return nil, err
		}
		for _, m := range resp.Members {
			if m.Status != tenantport.MemberStatusActive || m.Email == "" {
				continue
			}
			email, err := s.channels.SyncAccountEmail(ctx, a.TenantID, m.UserID, m.Email)
			if err != nil {
				return nil, err
			}
			push, err := s.channels.VerifiedChannels(ctx, a.TenantID, m.UserID, domain.ChannelPush)
			if err != nil {
				return nil, err
			}
			out = append(out, Recipient{UserID: m.UserID, Channels: append([]domain.ContactChannel{email}, push...)})
		}
		if resp.NextCursor == "" {
			return out, nil
		}
		cursor = resp.NextCursor
	}
}
