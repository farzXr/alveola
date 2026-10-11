// Package preferences — предпочтения оповещений пользователя (C4 L4
// 10d/03-preference-dnd-evaluator.puml; FR-28, FR-30, FR-30a; US-604):
// чтение и изменение с версией If-Match и отбор предпочтений адресатов
// тревоги. Решение о доставке — internal/notification/domain/prefs.
package preferences

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/notification/domain"
	"alveola/internal/notification/domain/prefs"
	"alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// Repo — хранилище предпочтений (notifications.notification_preferences;
// реализация — internal/notification/adapter/repo.Preferences). Методы
// работают в транзакции вызывающего с контекстом организации.
type Repo interface {
	Get(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (prefs.Preferences, bool, error)
	OfUsers(ctx context.Context, tx pgx.Tx, users []uuid.UUID) (map[uuid.UUID]prefs.Preferences, error)
	Lock(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error
	Upsert(ctx context.Context, tx pgx.Tx, userID uuid.UUID, p prefs.Preferences, at time.Time) error
}

// Contacts — действующие контактные каналы пользователя в транзакции
// вызывающего (internal/notification/adapter/repo.Channels): проверка
// контактов и запись предпочтений — одна транзакция.
type Contacts interface {
	ActiveOfUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID, channel domain.Channel) ([]domain.ContactChannel, error)
}

// Service — предпочтения оповещений.
type Service struct {
	pool     *pg.Pool
	repo     Repo
	contacts Contacts
	clock    clock.Clock
}

// New собирает сервис.
func New(pool *pg.Pool, repo Repo, contacts Contacts, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, contacts: contacts, clock: clk}
}

// errNoContact — канал предпочтений без подтверждённого контакта.
var errNoContact = errors.New("notification: канал предпочтений без подтверждённого контакта")

// GetChannelPreferences — port.Notifications (FR-28, FR-30).
func (s *Service) GetChannelPreferences(ctx context.Context, req port.GetChannelPreferencesRequest) (port.GetChannelPreferencesResponse, error) {
	var p prefs.Preferences
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		var err error
		p, err = s.current(ctx, tx, req.UserID)
		return err
	})
	if err != nil {
		return port.GetChannelPreferencesResponse{}, fmt.Errorf("notification: предпочтения: %w", err)
	}
	return port.GetChannelPreferencesResponse{Preferences: info(req.TenantID, req.UserID, p)}, nil
}

// SetChannelPreferences — port.Notifications (FR-28, FR-30, FR-30a): поля
// из UpdateMask поверх текущих предпочтений, в одной транзакции под
// блокировкой строки пользователя. Порядок проверок: состав запроса
// (канал, время, пояс — apperr.Invalid с полем), версия (If-Match —
// apperr.PreconditionFailed), контакты: каждый включённый канал и канал
// критических в окне тишины обязаны иметь подтверждённый контакт
// пользователя — иначе оповещение было бы некуда доставить
// (apperr.BadRequest, контракт: 400). Почта — адрес учётной записи —
// контакт есть всегда (гарантированный канал, решение Р-6).
func (s *Service) SetChannelPreferences(ctx context.Context, req port.SetChannelPreferencesRequest) (port.SetChannelPreferencesResponse, error) {
	if len(req.UpdateMask) == 0 {
		return port.SetChannelPreferencesResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/update_mask", Detail: "не указано, какие поля изменяются", Code: "required"})
	}
	patch, err := parse(req.Preferences)
	if err != nil {
		return port.SetChannelPreferencesResponse{}, err
	}
	var out prefs.Preferences
	err = s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		if err := s.repo.Lock(ctx, tx, req.UserID); err != nil {
			return err
		}
		cur, err := s.current(ctx, tx, req.UserID)
		if err != nil {
			return err
		}
		if req.IfMatch != "" && req.IfMatch != cur.ETag() {
			return apperr.Explained(apperr.PreconditionFailed, errors.New("notification: версия предпочтений устарела"),
				"Настройки изменены в другом окне: перечитайте их и повторите.")
		}
		next := cur
		for _, f := range req.UpdateMask {
			switch f {
			case port.PreferenceFieldChannels:
				next.EnabledChannels = patch.EnabledChannels
			case port.PreferenceFieldDoNotDisturb:
				next.DND = patch.DND
			case port.PreferenceFieldCriticalChannel:
				next.CriticalChannelDuringDND = patch.CriticalChannelDuringDND
			default:
				return apperr.InvalidInput(apperr.Violation{Pointer: "/update_mask", Detail: "неизвестное поле " + f,
					Code: "invalid-value"})
			}
		}
		if next, err = next.Normalize(); err != nil {
			return err
		}
		if err := s.checkContacts(ctx, tx, req.UserID, next); err != nil {
			return err
		}
		out = next
		return s.repo.Upsert(ctx, tx, req.UserID, next, s.clock.Now())
	})
	if err != nil {
		return port.SetChannelPreferencesResponse{}, fmt.Errorf("notification: изменение предпочтений: %w", err)
	}
	return port.SetChannelPreferencesResponse{Preferences: info(req.TenantID, req.UserID, out)}, nil
}

// checkContacts — у каждого канала, который предпочтения p обязуются
// использовать (prefs.Preferences.Required), есть подтверждённый контакт
// пользователя; почта — адрес учётной записи — есть всегда.
func (s *Service) checkContacts(ctx context.Context, tx pgx.Tx, userID uuid.UUID, p prefs.Preferences) error {
	for _, c := range p.Required() {
		if c == domain.ChannelEmail {
			continue
		}
		all, err := s.contacts.ActiveOfUser(ctx, tx, userID, c)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(all, func(ch domain.ContactChannel) bool { return ch.Status == domain.StatusVerified }) {
			return apperr.Explained(apperr.BadRequest, errNoContact,
				"Для канала «"+channelName(c)+"» нет подтверждённого контакта: сначала добавьте и подтвердите его.")
		}
	}
	return nil
}

// OfUsers — предпочтения адресатов users организации tenantID (отбор
// адресатов тревоги): у кого строки нет — значения по умолчанию.
func (s *Service) OfUsers(ctx context.Context, tenantID uuid.UUID, users []uuid.UUID) (map[uuid.UUID]prefs.Preferences, error) {
	var out map[uuid.UUID]prefs.Preferences
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		out, err = s.repo.OfUsers(ctx, tx, users)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("notification: предпочтения адресатов: %w", err)
	}
	for _, u := range users {
		if _, ok := out[u]; !ok {
			out[u] = prefs.Default()
		}
	}
	return out, nil
}

// current — предпочтения пользователя; строки нет — по умолчанию.
func (s *Service) current(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (prefs.Preferences, error) {
	p, found, err := s.repo.Get(ctx, tx, userID)
	if err != nil || !found {
		return prefs.Default(), err
	}
	return p, nil
}

// parse — предпочтения запроса порта в домене: канал вне перечня, время
// окна не «ЧЧ:ММ», неизвестный пояс и окно нулевой длины — apperr.Invalid
// с указателем поля REST.
func parse(in port.ChannelPreferences) (prefs.Preferences, error) {
	p := prefs.Preferences{EnabledChannels: slices.Clone(in.Channels), CriticalChannelDuringDND: in.CriticalChannelDuringDND}
	for _, c := range append(slices.Clone(in.Channels), in.CriticalChannelDuringDND) {
		if c != "" && !slices.Contains(prefs.Channels, c) {
			return prefs.Preferences{}, apperr.InvalidInput(apperr.Violation{Pointer: "/channels",
				Detail: "неизвестный канал", Code: "invalid-value"})
		}
	}
	if in.DoNotDisturb != nil {
		w, err := prefs.NewDNDWindow(in.DoNotDisturb.From, in.DoNotDisturb.To, in.DoNotDisturb.Timezone)
		switch {
		case errors.Is(err, prefs.ErrBadTimezone):
			return prefs.Preferences{}, apperr.InvalidInput(apperr.Violation{Pointer: "/doNotDisturb/timezone",
				Detail: "часовой пояс — идентификатор IANA, например Europe/Moscow", Code: "invalid-value"})
		case errors.Is(err, prefs.ErrEmptyWindow):
			return prefs.Preferences{}, apperr.InvalidInput(apperr.Violation{Pointer: "/doNotDisturb/to",
				Detail: "окно не может начинаться и заканчиваться в одно время", Code: "invalid-value"})
		case err != nil:
			return prefs.Preferences{}, apperr.InvalidInput(apperr.Violation{Pointer: "/doNotDisturb/from",
				Detail: "время окна — ЧЧ:ММ", Code: "invalid-format"})
		}
		p.DND = &w
	}
	return p, nil
}

// info — предпочтения в типах порта.
func info(tenantID, userID uuid.UUID, p prefs.Preferences) port.ChannelPreferences {
	out := port.ChannelPreferences{TenantID: tenantID, UserID: userID, Channels: slices.Clone(p.EnabledChannels),
		CriticalChannelDuringDND: p.CriticalChannelDuringDND, ETag: p.ETag()}
	if p.DND != nil {
		out.DoNotDisturb = &port.DoNotDisturbWindow{From: p.DND.FromClock(), To: p.DND.ToClock(), Timezone: p.DND.Timezone}
	}
	return out
}

// channelName — название канала в пояснении.
func channelName(c domain.Channel) string {
	switch c {
	case domain.ChannelPush:
		return "push"
	case domain.ChannelSMS:
		return "SMS"
	case domain.ChannelEmail:
		return "эл. почта"
	default:
		return string(c)
	}
}
