// Package assembly — сборка модуля Tenant Management, общая у монолита и
// сервиса tenant (R2.5.6): прикладной сервис с публикацией tenants.outbox,
// очередь заданий схемы tenants (окончание пробного периода), проекции
// занятого правилами и устройствами, служебные команды и сверка отношений
// публикатора tenants.outbox. cmd/ решает, какой процесс её запускает;
// состав один, иначе поведение до и после выделения различалось бы.
package assembly

import (
	"log/slog"

	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/authz/permify/graph"
	"alveola/internal/platform/authz/permify/relpub"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	tenantbus "alveola/internal/tenant/adapter/bus"
	tenantjobs "alveola/internal/tenant/adapter/jobs"
	tenantrepo "alveola/internal/tenant/adapter/repo"
	tenantapp "alveola/internal/tenant/app"
	"alveola/internal/tenant/app/deviceusage"
	"alveola/internal/tenant/app/relations"
	"alveola/internal/tenant/app/ruleusage"
	tenantdomain "alveola/internal/tenant/domain"
)

// Outbox — исходящая таблица модуля (0030101_tenants_schema.sql).
const Outbox = outbox.Table("tenants")

// KafkaPrincipal — принципал контекста в Kafka (deploy/staging/kafka-users.yaml):
// запись tenant.*, notifications.requested и activity.recorded, чтение
// rules.changed и device.binding.changed (проекции); группы с префиксом
// tenant.
const KafkaPrincipal = "tenant-management"

// Bus — шина процесса: подписки и публикатор исходящей таблицы.
type Bus interface {
	msgbus.Subscriber
	Publisher(t outbox.Table) (msgbus.Publisher, error)
}

// Module — модуль tenant процесса serve и сервиса tenant (R0.4.3):
// события регистрации организации (tenant.member.changed) и запросы писем
// приглашения (notifications.requested, R0.4.7) — через tenants.outbox
// шины. Токены приглашений запечатываются ключом платформы. Адреса
// участников и приглашений — шифротекстом ключом организации и
// имитовставкой с ключом crypto.hmac_key (FR-28c, R0.10.8). Устройства и
// правила площадок для запрета удаления непустой площадки (FR-59) — порты
// Device Identity и Monitoring & Rules: в монолите в процессе, в сервисе —
// gRPC-клиенты.
func Module(cfg config.Config, pool *pg.Pool, bus Bus, cipher *crypto.Cipher, keys *crypto.TenantKeys,
	devices tenantapp.Devices, rules tenantapp.Rules, clk clock.Clock, logger *slog.Logger) (*tenantapp.Service, error) {
	events, err := bus.Publisher(Outbox)
	if err != nil {
		return nil, err
	}
	mac, err := crypto.MACFromConfig(cfg.Crypto)
	if err != nil {
		return nil, err
	}
	emails := crypto.NewField(keys, mac, tenantdomain.AccountEmailField)
	return Service(pool, events, cipher, emails, devices, rules, clk, logger)
}

// OutboxService — модуль tenant служебных команд: публикатор только
// записывает события в tenants.outbox, подписчикам их передаёт шина
// процесса, в котором работает модуль.
func OutboxService(pool *pg.Pool, clk clock.Clock) (*tenantapp.Service, error) {
	events, err := inproc.OutboxPublisher(Outbox, clk)
	if err != nil {
		return nil, err
	}
	return Service(pool, events, nil, nil, nil, nil, clk, slog.Default())
}

// Service — модуль tenant с тарифной таблицей 14-pricing-model.md; events —
// публикатор tenants.outbox (в serve — шины, в служебных командах —
// inproc.OutboxPublisher); sealer — ключ запечатывания токенов приглашений
// (nil — приглашения недоступны: служебным подкомандам они не нужны);
// emails — поле адреса учётной записи (R0.10.8; nil — регистрация с
// владельцем и приглашения недоступны); devices и rules — порты Device
// Identity и Monitoring & Rules для запрета удаления непустой площадки
// (nil — проверка недоступна). Отношения движка авторизации пишутся в
// tenants.outbox всегда (R1.3.2): публикует их отдельный процесс
// outbox-publisher tenant.
func Service(pool *pg.Pool, events msgbus.Publisher, sealer *crypto.Cipher, emails *crypto.Field,
	devices tenantapp.Devices, rules tenantapp.Rules, clk clock.Clock, logger *slog.Logger) (*tenantapp.Service, error) {
	rel, err := relation.NewWriter(Outbox, clk)
	if err != nil {
		return nil, err
	}
	d := tenantapp.Deps{
		Pool: pool, Tenants: tenantrepo.NewTenantRepo(), Members: tenantrepo.NewMemberRepo(),
		Invitations: tenantrepo.NewInvitationRepo(), Sites: tenantrepo.NewSiteRepo(), SiteRoles: tenantrepo.NewSiteRoleRepo(),
		Plans: tenantdomain.DefaultPlanCatalog(), DataRequests: tenantrepo.NewDataRequestRepo(),
		Events: events, Relations: rel, Clock: clk, Logger: logger,
	}
	if sealer != nil {
		d.Sealer = sealer
	}
	if emails != nil {
		d.Emails = emails
	}
	if devices != nil {
		d.Devices = devices
	}
	if rules != nil {
		d.Rules = rules
	}
	if pool != nil {
		d.RuleUsage = ruleusage.New(pool, tenantrepo.RuleUsageRepo{})
		d.DeviceUsage = deviceusage.New(pool, tenantrepo.DeviceUsageRepo{})
	}
	return tenantapp.New(d), nil
}

// NewJobs — очередь заданий модуля в схеме tenants (R0.4.4): периодическое
// окончание пробного периода (FR-42). Задание ставит лидер очереди — одна
// реплика из всех.
func NewJobs(pool *pg.Pool, svc *tenantapp.Service, logger *slog.Logger) (*jobs.Client, error) {
	c, err := jobs.New(pool, jobs.Config{Schema: "tenants", Logger: logger})
	if err != nil {
		return nil, err
	}
	if err := tenantjobs.Register(c, svc.Trials()); err != nil {
		return nil, err
	}
	return c, nil
}

// RuleUsage — подписка на rules.changed: проекция занятого правилами для
// отчёта об использовании (R2.5.4, G7-07). Регистрируется до запуска шины.
func RuleUsage(pool *pg.Pool, bus msgbus.Subscriber) (*tenantbus.Rules, error) {
	r := tenantbus.NewRules(ruleusage.New(pool, tenantrepo.RuleUsageRepo{}))
	if err := bus.Subscribe(r.Subscription()); err != nil {
		return nil, err
	}
	return r, nil
}

// DeviceUsage — подписка на device.binding.changed: проекция закреплённых
// устройств для отчёта об использовании и числа устройств площадок
// (R2.5.5, G7-07).
func DeviceUsage(pool *pg.Pool, bus msgbus.Subscriber) (*tenantbus.Devices, error) {
	d := tenantbus.NewDevices(deviceusage.New(pool, tenantrepo.DeviceUsageRepo{}))
	if err := bus.Subscribe(d.Subscription()); err != nil {
		return nil, err
	}
	return d, nil
}

// RelationPublisher — публикатор отношений tenants.outbox (R1.3.2): типы
// organization и site, аренда записей ролью И-24 (R2.5.6), сверка таблиц
// модуля с движком (R1.3.4). Запускают tenant outbox-publisher и alveola
// outbox-publisher tenant.
var RelationPublisher = relpub.Spec{
	Table: Outbox, Entities: []string{permify.TypeOrganization, permify.TypeSite}, Role: pg.RoleTenantsPublisher,
	Check: func(pool *pg.Pool, g *graph.Reader, w *relation.Writer, logger *slog.Logger) outbox.Check {
		c := relations.New(pool, tenantrepo.NewTenantRepo(), tenantrepo.NewMemberRepo(), tenantrepo.NewSiteRepo(),
			tenantrepo.NewSiteRoleRepo(), g, w, logger)
		return outbox.Check{Name: relations.CheckName, Run: c.Run}
	},
}
