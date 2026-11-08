package main

import (
	"context"
	"io"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	tenantassembly "alveola/internal/tenant/adapter/assembly"
	tenantbus "alveola/internal/tenant/adapter/bus"
	tenantcli "alveola/internal/tenant/adapter/cli"
	tenantapp "alveola/internal/tenant/app"
)

// tenantCmd — служебные операции над организациями (R0.3.1,
// internal/tenant/adapter/cli): создание организации без регистрации и
// просмотр её пределов. Подкоманда работает пользователем приложения
// alveola (pg.dsn) через тот же порт, что и приложение. В кластере модуль
// работает сервисом tenant (R2.5.6), и подкоманда — его: kubectl exec в
// под сервиса (13-runbook.md).
func tenantCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return tenantcli.Run(ctx, nil, "alveola", args, stdout)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer cleanup()
	svc, err := newTenantOutboxService(pool, clock.System{})
	if err != nil {
		return err
	}
	return tenantcli.Run(ctx, svc, "alveola", args, stdout)
}

// tenantsOutbox — исходящая таблица модуля tenant.
const tenantsOutbox = tenantassembly.Outbox

// newTenantOutboxService — модуль tenant служебных команд: публикатор
// только записывает события в outbox (tenantassembly.OutboxService).
func newTenantOutboxService(pool *pg.Pool, clk clock.Clock) (*tenantapp.Service, error) {
	return tenantassembly.OutboxService(pool, clk)
}

// newTenantRuleUsage — подписка модуля tenant на rules.changed: проекция
// занятого правилами для отчёта об использовании (R2.5.4, G7-07). Подписка
// регистрируется до запуска шины и работает при любом месте модуля
// monitoring: в процессе события идут через ту же шину.
func newTenantRuleUsage(pool *pg.Pool, bus EventBus) (*tenantbus.Rules, error) {
	return tenantassembly.RuleUsage(pool, bus)
}

// newTenantDeviceUsage — подписка модуля tenant на device.binding.changed:
// проекция закреплённых устройств для отчёта об использовании и числа
// устройств площадок (R2.5.5, G7-07). Как и подписка правил, работает при
// любом месте модулей устройств.
func newTenantDeviceUsage(pool *pg.Pool, bus EventBus) (*tenantbus.Devices, error) {
	return tenantassembly.DeviceUsage(pool, bus)
}
