package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	deviceport "alveola/internal/device/identity/port"
	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	tenantbus "alveola/internal/tenant/adapter/bus"
	tenantrepo "alveola/internal/tenant/adapter/repo"
	tenantapp "alveola/internal/tenant/app"
	"alveola/internal/tenant/app/deviceusage"
	"alveola/internal/tenant/app/ruleusage"
	tenantdomain "alveola/internal/tenant/domain"
	tenantport "alveola/internal/tenant/port"
)

// tenantUsage — справка служебной подкоманды tenant.
const tenantUsage = `использование:
  alveola tenant create --name <имя> [--plan trial|basic|pro|enterprise]
  alveola tenant show --id <tenant_id>`

// tenantCmd — служебные операции над организациями (R0.3.1): создание
// организации без регистрации и просмотр её пределов. Нужны тестовому
// контуру и ручной проверке до появления регистрации (R0.4.3); в
// кластере выполняются задачей Kubernetes или kubectl exec (R0.3.9).
// Подкоманда работает пользователем приложения alveola (pg.dsn) через
// тот же порт port.Tenant, что и приложение, — в обход прикладного
// слоя запись не идёт.
func tenantCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(tenantUsage)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	svc, cleanup, err := newTenantCLI(ctx, cfg)
	if err != nil {
		return err
	}
	defer cleanup()
	return runTenantCmd(ctx, svc, args, stdout)
}

// tenantsOutbox — исходящая таблица модуля tenant (0030101_tenants_schema.sql).
const tenantsOutbox = outbox.Table("tenants")

// newTenantCLI собирает модуль tenant без остального приложения: шина,
// слушатели и подписчик MQTT служебной команде не нужны. События
// записываются в tenants.outbox, а подписчикам их передаёт шина процесса
// serve (inproc.OutboxPublisher).
func newTenantCLI(ctx context.Context, cfg config.Config) (tenantport.Tenant, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	svc, err := newTenantOutboxService(pool, clock.System{})
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return svc, cleanup, nil
}

// newTenantOutboxService — модуль tenant служебных команд: публикатор
// только записывает события в outbox.
func newTenantOutboxService(pool *pg.Pool, clk clock.Clock) (*tenantapp.Service, error) {
	events, err := inproc.OutboxPublisher(tenantsOutbox, clk)
	if err != nil {
		return nil, err
	}
	return newTenantService(pool, events, nil, nil, nil, nil, clk, slog.Default())
}

// newTenantService — модуль tenant с тарифной таблицей
// 14-pricing-model.md; events — публикатор tenants.outbox (в serve — шины,
// в служебных командах — inproc.OutboxPublisher); sealer — ключ
// запечатывания токенов приглашений (nil — приглашения недоступны:
// служебным подкомандам они не нужны, и ключ платформы им не обязателен);
// emails — поле адреса учётной записи (R0.10.8; nil — регистрация с
// владельцем и приглашения недоступны, служебным подкомандам не нужны);
// devices и rules — порты Device Identity и Monitoring & Rules для отчёта
// об использовании (R0.4.12, R0.7.1; nil — отчёт недоступен: служебным
// подкомандам он не нужен). Отношения движка авторизации пишутся в
// tenants.outbox всегда (R1.3.2), в serve и в служебных подкомандах
// одинаково: публикует их отдельный процесс alveola outbox-publisher tenant.
func newTenantService(pool *pg.Pool, events msgbus.Publisher, sealer *crypto.Cipher, emails *crypto.Field,
	devices deviceport.DeviceRegistry, rules monitoringport.MonitoringRules, clk clock.Clock,
	logger *slog.Logger) (*tenantapp.Service, error) {
	relations, err := relation.NewWriter(tenantsOutbox, clk)
	if err != nil {
		return nil, err
	}
	d := tenantapp.Deps{
		Pool: pool, Tenants: tenantrepo.NewTenantRepo(), Members: tenantrepo.NewMemberRepo(),
		Invitations: tenantrepo.NewInvitationRepo(), Sites: tenantrepo.NewSiteRepo(), SiteRoles: tenantrepo.NewSiteRoleRepo(), Plans: tenantdomain.DefaultPlanCatalog(),
		DataRequests: tenantrepo.NewDataRequestRepo(),
		Events:       events, Relations: relations, Clock: clk, Logger: logger,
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

// runTenantCmd выполняет подкоманду над готовым портом (тесты передают
// свой).
func runTenantCmd(ctx context.Context, svc tenantport.Tenant, args []string, stdout io.Writer) error {
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("tenant create", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		name := fs.String("name", "", "имя организации")
		plan := fs.String("plan", "trial", "тариф: trial, basic, pro, enterprise")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("tenant create: %w\n%s", err, tenantUsage)
		}
		p, err := tenantdomain.ParsePlan(*plan)
		if err != nil {
			return err
		}
		resp, err := svc.CreateTenant(ctx, tenantport.CreateTenantRequest{Name: *name, Plan: p})
		if err != nil {
			return err
		}
		return printTenant(stdout, resp.Tenant)
	case "show":
		fs := flag.NewFlagSet("tenant show", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		id := fs.String("id", "", "идентификатор организации")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("tenant show: %w\n%s", err, tenantUsage)
		}
		tenantID, err := uuid.Parse(*id)
		if err != nil {
			return fmt.Errorf("tenant show: --id: %w", err)
		}
		t, err := svc.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: tenantID})
		if err != nil {
			return err
		}
		limits, err := svc.GetPlanLimits(ctx, tenantport.GetPlanLimitsRequest{TenantID: tenantID})
		if err != nil {
			return err
		}
		if err := printTenant(stdout, t.Tenant); err != nil {
			return err
		}
		return printLimits(stdout, limits)
	default:
		return fmt.Errorf("tenant: неизвестная операция %q\n%s", args[0], tenantUsage)
	}
}

// printTenant печатает организацию строками «ключ: значение»: первая
// строка — tenant_id, её удобно взять в сценарии (| head -1 | cut -d' ' -f2).
func printTenant(w io.Writer, t tenantport.TenantInfo) error {
	lines := []string{
		"tenant_id: " + t.TenantID.String(),
		"name: " + t.Name,
		"plan: " + string(t.Plan),
		"status: " + string(t.Status),
		"created_at: " + t.CreatedAt.Format(time.RFC3339),
	}
	if !t.TrialEndsAt.IsZero() {
		lines = append(lines, "trial_ends_at: "+t.TrialEndsAt.Format(time.RFC3339))
	}
	_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
	return err
}

func printLimits(w io.Writer, l tenantport.GetPlanLimitsResponse) error {
	channels := make([]string, len(l.AvailableChannels))
	for i, c := range l.AvailableChannels {
		channels[i] = string(c)
	}
	_, err := fmt.Fprintf(w, "device_limit: %d\nrules_per_device_limit: %d\nuser_limit: %d\n"+
		"site_limit: %d\nhistory_retention_days: %d\navailable_channels: %s\n"+
		"sms_quota_per_month: %d\nlimits_overridden: %t\n",
		l.DeviceLimit, l.RulesPerDeviceLimit, l.UserLimit, l.SiteLimit, l.HistoryRetentionDays,
		strings.Join(channels, ","), l.SMSQuotaPerMonth, l.LimitsOverridden)
	return err
}

// newTenantRuleUsage — подписка модуля tenant на rules.changed: проекция
// занятого правилами для отчёта об использовании (R2.5.4, G7-07). Подписка
// регистрируется до запуска шины и работает при любом месте модуля
// monitoring: в процессе события идут через ту же шину.
func newTenantRuleUsage(pool *pg.Pool, bus EventBus) (*tenantbus.Rules, error) {
	r := tenantbus.NewRules(ruleusage.New(pool, tenantrepo.RuleUsageRepo{}))
	if err := bus.Subscribe(r.Subscription()); err != nil {
		return nil, err
	}
	return r, nil
}

// newTenantDeviceUsage — подписка модуля tenant на device.binding.changed:
// проекция закреплённых устройств для отчёта об использовании и числа
// устройств площадок (R2.5.5, G7-07). Как и подписка правил, работает при
// любом месте модулей устройств.
func newTenantDeviceUsage(pool *pg.Pool, bus EventBus) (*tenantbus.Devices, error) {
	d := tenantbus.NewDevices(deviceusage.New(pool, tenantrepo.DeviceUsageRepo{}))
	if err := bus.Subscribe(d.Subscription()); err != nil {
		return nil, err
	}
	return d, nil
}
