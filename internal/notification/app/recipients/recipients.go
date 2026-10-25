// Package recipients — отбор адресатов оповещения о тревоге (C4 L4
// 10d/02-recipient-selector.puml; FR-28, FR-58; US-605).
//
// Адресаты — активные участники организации в пределах области действия
// (R1.3.9; 10d/02, scopeFilter): тревога нераспределённого устройства —
// только участникам с ролью уровня организации (unassignedRule, FR-10a);
// тревога площадки — участникам, которых движок авторизации называет
// обратным запросом «у кого право view на площадку» (один вызов на
// тревогу, authz.SubjectLookup), пересечённым с перечнем участников:
// движок может назвать уже исключённого, если кортеж не удалён.
// Получателю вне области действия запись журнала не создаётся (US-605).
//
// Движок недоступен — деградация (риск R-7; 09-reliability-model.md,
// раздел 5.2): оповещение получают участники с ролью уровня организации
// (они известны из перечня участников без движка), участники только с
// ролями площадок — нет; счётчик alveola_notification_recipients_degraded
// и запись в журнал процесса. Это сужает охват, но не останавливает
// доставку критического оповещения и не раскрывает площадку тем, кто её
// не видит. Прежняя редакция 10d/02 (failClosedRule: повторять событие до
// восстановления движка) заменена требованием R-7 — запись сверки
// документации.
//
// Каналы каждого адресата — адрес его учётной записи (гарантированный
// канал, решение Р-6): Selector заводит его, если его ещё нет
// (channels.Manager.SyncAccountEmail); адрес берётся из перечня
// участников модуля tenant, а не хранится здесь (10d/02, Recipient:
// «Email берётся из профиля IdP»). Плюс подтверждённые push-подписки
// (R0.8.6). С R1.6.4 из них выбираются каналы по предпочтениям адресата
// и окну «Не беспокоить» (10d/03; route). С R2.7.3 push — один канал из
// подтверждённых, первый в порядке резидентности провайдеров
// (domain/push, 10d/05): остальные — резерв доставки при отказе.
package recipients

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/notification/domain"
	"alveola/internal/notification/domain/prefs"
	"alveola/internal/notification/domain/push"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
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

// Preferences — предпочтения оповещений адресатов
// (*preferences.Service, R1.6.4): у кого их нет — значения по умолчанию.
type Preferences interface {
	OfUsers(ctx context.Context, tenantID uuid.UUID, users []uuid.UUID) (map[uuid.UUID]prefs.Preferences, error)
}

// Recipient — адресат: пользователь и его каналы доставки (10d/02,
// Recipient). Suppressed — каналы, по которым оповещение подавлено по
// правилу (окно «Не беспокоить», R1.6.4) с причиной Reason: доставка
// записывает их в журнал со статусом SUPPRESSED, а не опускает (10d/03:
// недоставка по правилу отличима от недоставки по сбою).
type Recipient struct {
	UserID     uuid.UUID
	Channels   []domain.ContactChannel
	Suppressed []domain.ContactChannel
	Reason     domain.SuppressionReason
}

// membersPage — размер страницы перечня участников.
const membersPage = 200

// DegradedMetric — отборы получателей без движка авторизации (риск R-7):
// в /metrics — alveola_notification_recipients_degraded_total. Рост —
// следствие недоступности движка, которую уже поднимает AL-AUTHZ-AVAIL.
const DegradedMetric = "alveola_notification_recipients_degraded"

// Deps — зависимости отбора.
type Deps struct {
	Members  Members
	Channels Channels
	// Scope — обратный запрос движка авторизации (authz.SubjectLookup).
	Scope authz.SubjectLookup
	// Preferences — предпочтения адресатов (R1.6.4); nil — значения по
	// умолчанию у всех (все каналы, окна тишины нет).
	Preferences Preferences
	// Clock — момент решения об окне «Не беспокоить»; nil — системные.
	Clock clock.Clock
	// MeterProvider — nil: глобальный провайдер метрик.
	MeterProvider metric.MeterProvider
	// Logger — nil: slog.Default().
	Logger *slog.Logger
}

// Selector — отбор адресатов (10d/02, Selector).
type Selector struct {
	members  Members
	channels Channels
	scope    authz.SubjectLookup
	prefs    Preferences
	clock    clock.Clock
	degraded metric.Int64Counter
	logger   *slog.Logger
}

// New собирает отбор адресатов.
func New(d Deps) (*Selector, error) {
	mp := d.MeterProvider
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	degraded, err := mp.Meter("alveola/internal/notification/app/recipients").Int64Counter(DegradedMetric,
		metric.WithDescription("Отборы получателей оповещения без движка авторизации: только роли уровня организации"))
	if err != nil {
		return nil, fmt.Errorf("notification: метрика деградации отбора: %w", err)
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	clk := d.Clock
	if clk == nil {
		clk = clock.System{}
	}
	return &Selector{members: d.Members, channels: d.Channels, scope: d.Scope, prefs: d.Preferences, clock: clk,
		degraded: degraded, logger: logger}, nil
}

// Select — адресаты тревоги a в пределах области действия (FR-58): у
// каждого — каналы по его предпочтениям (R1.6.4; route). Приглашённые и
// исключённые оповещений не получают. Отказ перечня участников, каналов
// или предпочтений — ошибка: шина повторит событие; отказ движка —
// деградация (см. пакет).
func (s *Selector) Select(ctx context.Context, a domain.AlertRef) ([]Recipient, error) {
	members, err := s.active(ctx, a.TenantID)
	if err != nil {
		return nil, err
	}
	allowed, err := s.allowed(ctx, a, members)
	if err != nil {
		return nil, err
	}
	var users []uuid.UUID
	for _, m := range members {
		if allowed[m.UserID] {
			users = append(users, m.UserID)
		}
	}
	preferences := map[uuid.UUID]prefs.Preferences{}
	if s.prefs != nil && len(users) > 0 {
		if preferences, err = s.prefs.OfUsers(ctx, a.TenantID, users); err != nil {
			return nil, err
		}
	}
	now := s.clock.Now()
	var out []Recipient
	for _, m := range members {
		if !allowed[m.UserID] {
			continue
		}
		email, err := s.channels.SyncAccountEmail(ctx, a.TenantID, m.UserID, m.Email)
		if err != nil {
			return nil, err
		}
		pushes, err := s.channels.VerifiedChannels(ctx, a.TenantID, m.UserID, domain.ChannelPush)
		if err != nil {
			return nil, err
		}
		p, ok := preferences[m.UserID]
		if !ok {
			p = prefs.Default()
		}
		r := route(p, a.Severity, now, email, pushes)
		r.UserID = m.UserID
		if len(r.Channels) > 0 || len(r.Suppressed) > 0 {
			out = append(out, r)
		}
	}
	return out, nil
}

// route — каналы адресата по решению prefs.Decide (10d/03, 10d/04):
// контакты включённых видов (почта — адрес учётной записи, push — один
// подтверждённый канал по порядку резидентности провайдеров, push.Select,
// R2.7.3; SMS на R1 нет); в окне тишины некритическое —
// подавлено по тем же каналам (запись журнала с причиной), критическое —
// одним выбранным видом. Критическое оповещение, которому по
// предпочтениям не нашлось ни одного контакта (выбранный вид без
// подписки, все каналы выключены), уходит гарантированным каналом —
// адресом учётной записи (channelOverrideRule): молча не доставить
// критическое нельзя (FR-30a). Некритическое без каналов не доставляется
// и записи не получает: пользователь сам выключил эти каналы (FR-28).
func route(p prefs.Preferences, sev domain.Severity, at time.Time, email domain.ContactChannel,
	pushes []domain.ContactChannel) Recipient {
	d := prefs.Decide(p, sev, at)
	var chosen []domain.ContactChannel
	for _, c := range d.Channels {
		switch c {
		case domain.ChannelEmail:
			chosen = append(chosen, email)
		case domain.ChannelPush:
			if pc, ok := push.Select(pushes); ok {
				chosen = append(chosen, pc)
			}
		case domain.ChannelSMS:
		}
	}
	if d.Suppressed {
		return Recipient{Suppressed: chosen, Reason: d.Reason}
	}
	if len(chosen) == 0 && sev == domain.SeverityCritical {
		chosen = []domain.ContactChannel{email}
	}
	return Recipient{Channels: chosen}
}

// allowed — участники members в области действия тревоги a.
func (s *Selector) allowed(ctx context.Context, a domain.AlertRef, members []tenantport.MembershipInfo) (map[uuid.UUID]bool, error) {
	orgWide := func() map[uuid.UUID]bool {
		out := map[uuid.UUID]bool{}
		for _, m := range members {
			if m.Role != "" {
				out[m.UserID] = true
			}
		}
		return out
	}
	if a.SiteID == uuid.Nil {
		return orgWide(), nil // unassignedRule: только роли уровня организации
	}
	subjects, err := s.scope.Subjects(ctx, a.TenantID, authz.PermView, authz.Site(a.SiteID))
	if apperr.Is(err, apperr.Unavailable) {
		s.degraded.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", "authz_unavailable")))
		s.logger.WarnContext(ctx, "движок авторизации недоступен: оповещение — только ролям уровня организации",
			"alert_id", a.AlertID, "site_id", a.SiteID, "err", err)
		return orgWide(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("notification: область действия получателей: %w", err)
	}
	out := make(map[uuid.UUID]bool, len(subjects))
	for _, id := range subjects {
		out[id] = true
	}
	return out, nil
}

// active — активные участники организации с адресом учётной записи.
func (s *Selector) active(ctx context.Context, tenantID uuid.UUID) ([]tenantport.MembershipInfo, error) {
	var out []tenantport.MembershipInfo
	cursor := ""
	for {
		resp, err := s.members.ListMembers(ctx, tenantport.ListMembersRequest{TenantID: tenantID, Cursor: cursor, Limit: membersPage})
		if err != nil {
			return nil, err
		}
		for _, m := range resp.Members {
			if m.Status == tenantport.MemberStatusActive && m.Email != "" {
				out = append(out, m)
			}
		}
		if resp.NextCursor == "" {
			return out, nil
		}
		cursor = resp.NextCursor
	}
}
