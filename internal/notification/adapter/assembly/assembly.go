// Package assembly — сборка потоков модуля Notifications, общая у монолита
// и сервиса notification (R2.5.2): подписки на шину, очередь доставки,
// отправители. cmd/ решает, какой процесс её запускает, а состав зависимостей
// и порядок регистрации — один: расхождение сборок значило бы разное
// поведение до и после выделения.
package assembly

import (
	"context"
	"errors"

	"alveola/internal/notification/adapter/bus"
	"alveola/internal/notification/adapter/email"
	notificationjobs "alveola/internal/notification/adapter/jobs"
	"alveola/internal/notification/adapter/push"
	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/app/preferences"
	"alveola/internal/notification/app/recipients"
	"alveola/internal/notification/app/system"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	tenantport "alveola/internal/tenant/port"
)

// ErrNoSubjectLookup — реализация порта авторизации без обратного запроса:
// отбор получателей по области действия невозможен (дефект сборки).
var ErrNoSubjectLookup = errors.New("authz: реализация порта не поддерживает обратный запрос субъектов")

// Tenants — порт модуля tenant: в монолите в процессе, в сервисе — по gRPC.
type Tenants interface {
	ListMembers(ctx context.Context, req tenantport.ListMembersRequest) (tenantport.ListMembersResponse, error)
	GetTenant(ctx context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error)
}

// Deps — зависимости потоков модуля.
type Deps struct {
	Pool        *pg.Pool
	Bus         msgbus.Subscriber
	Jobs        *Jobs
	Email       *email.Adapter
	Push        *push.Providers
	Channels    *channels.Manager
	Preferences *preferences.Service
	Tenants     Tenants
	Access      authz.Authorizer
	Cipher      *crypto.Cipher
	Clock       clock.Clock
	Telemetry   *otel.Telemetry
}

// NewEmail — канал электронной почты (R0.3.6): один адаптер на процесс для
// оповещений о тревогах и системных уведомлений (R0.4.7). Шаблоны писем
// разбираются здесь: ошибка шаблона — отказ запуска, а не отказ первого
// оповещения (10d/08).
func NewEmail(cfg config.Config, clk clock.Clock) (*email.Adapter, error) {
	tmpl, err := email.ParseTemplates()
	if err != nil {
		return nil, err
	}
	relay, err := email.NewSMTPRelay(cfg.SMTP, clk)
	if err != nil {
		return nil, err
	}
	return email.New(relay, tmpl, email.Config{From: cfg.SMTP.From, BaseURL: cfg.HTTP.PublicBaseURL}), nil
}

// Delivery собирает доставку оповещений о тревогах (R0.3.6, R0.8.2, R0.8.3):
// подписка на alerts.events — отбор адресатов по участникам организации с
// каналом EMAIL — адресом учётной записи, по записи журнала доставки и
// заданию очереди notifications на каждый канал в одной транзакции;
// исполнитель задания расшифровывает адрес канала и отправляет письмо.
// Подписка и исполнитель регистрируются до запуска шины и очереди. Адресаты
// — в пределах области действия (R1.3.9): обратный запрос и проверка перед
// отправкой — порт авторизации. Каналы адресата — по его предпочтениям и
// окну «Не беспокоить» (R1.6.4).
func Delivery(d Deps) (*bus.Consumer, error) {
	senders := map[domain.Channel]delivery.Sender{domain.ChannelEmail: d.Email}
	if s := d.Push.Dispatcher(); s != nil {
		// R0.8.6 — подписки браузеров, R2.7.3 — токены приложения: один
		// отправитель канала, адаптер — по провайдеру записи.
		senders[domain.ChannelPush] = s
	}
	lookup, ok := d.Access.(authz.SubjectLookup)
	if !ok {
		return nil, ErrNoSubjectLookup
	}
	logger, meter := d.Telemetry.Logger, d.Telemetry.MeterProvider
	selector, err := recipients.New(recipients.Deps{Members: d.Tenants, Channels: d.Channels, Scope: lookup,
		Preferences: d.Preferences, Clock: d.Clock, MeterProvider: meter, Logger: logger})
	if err != nil {
		return nil, err
	}
	svc := delivery.New(delivery.Deps{Pool: d.Pool, Deliveries: repo.New(), Queue: d.Jobs.Queue(), Recipients: selector,
		Addresses: d.Channels, Senders: senders, Access: d.Access, Clock: d.Clock, Logger: logger})
	if err := notificationjobs.Register(d.Jobs.Client, svc, notificationjobs.Options{Clock: d.Clock, Meter: meter}); err != nil {
		return nil, err
	}
	// Очередь уведомлений в RabbitMQ (R2.4.1): исходящая очередь и
	// выделенные пулы потребителей; без rabbitmq.url — ничего.
	if err := d.Jobs.registerBroker(svc, d.Clock, meter); err != nil {
		return nil, err
	}
	consumer := bus.New(svc)
	if err := d.Bus.Subscribe(consumer.Subscription()); err != nil {
		return nil, err
	}
	return consumer, nil
}

// System собирает второй вход модуля (R0.4.7): подписка на
// notifications.requested — письмо-приглашение. Токен приглашения приходит
// запечатанным ключом платформы и распечатывается тем же ключом. Здесь же —
// подписка notification.quota на usage.threshold.reached: письмо владельцам
// о достижении 80 % предела тарифа (R1.6.5). Подписки регистрируются до
// запуска шины.
func System(d Deps) (*bus.System, error) {
	svc := system.New(d.Pool, repo.New(), d.Email, d.Clock, d.Telemetry.Logger)
	svc.SetTenants(d.Tenants)
	consumer := bus.NewSystem(svc, d.Cipher)
	if err := d.Bus.Subscribe(consumer.Subscription()); err != nil {
		return nil, err
	}
	if err := d.Bus.Subscribe(bus.NewQuota(svc).Subscription()); err != nil {
		return nil, err
	}
	return consumer, nil
}

// Members собирает подписку на tenant.member.changed (R0.8.1): канал EMAIL
// нового участника, отзыв каналов исключённого. Подписка регистрируется до
// запуска шины.
func Members(d Deps) (*bus.Members, error) {
	consumer := bus.NewMembers(d.Channels, d.Telemetry.Logger)
	if err := d.Bus.Subscribe(consumer.Subscription()); err != nil {
		return nil, err
	}
	return consumer, nil
}
