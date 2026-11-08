// Package assembly — сборка модуля Platform Admin & Audit, общая у монолита
// и сервиса admin (R2.5.6): журнал операторов, журнал действий организации
// с подписками, сводка состояния платформы и уничтожение ключей
// организации. cmd/ решает, какой процесс её запускает; состав один.
package assembly

import (
	"log/slog"

	adminbus "alveola/internal/admin/adapter/bus"
	adminrepo "alveola/internal/admin/adapter/repo"
	adminapp "alveola/internal/admin/app"
	"alveola/internal/admin/app/activity"
	"alveola/internal/admin/app/health"
	"alveola/internal/admin/app/keyshred"
	"alveola/internal/admin/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/baokeys"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	tenantport "alveola/internal/tenant/port"
)

// KafkaPrincipal — принципал контекста в Kafka (deploy/staging/kafka-users.yaml):
// чтение activity.recorded и tenant.status.changed, группы с префиксом admin.
const KafkaPrincipal = "admin"

// Admin — журнал операторов (R1.4.2): запись ролью alveola_audit_writer
// (только INSERT), чтение — alveola_audit_reader (И-9), персональные
// данные — шифротекстом ключа организации; отказы записи — счётчик для
// AL-AUDIT-FAIL (R1.7.3). Название организации — порт Tenant.
func Admin(pool *pg.Pool, keys *crypto.TenantKeys, tenants tenantport.Tenant, clk clock.Clock,
	tel *otel.Telemetry) (port.PlatformAdmin, error) {
	repo, err := adminrepo.NewAuditRepo(pool).WithMetrics(tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	return adminapp.New(adminapp.Deps{Repo: repo, Reader: adminrepo.NewAuditReader(pool),
		Keys: keys, Tenants: tenants, Clock: clk, Logger: tel.Logger}), nil
}

// ActivityLog — журнал действий внутри организации (R2.7.1): записи — по
// событию activity.recorded модулей-источников, срок хранения — по тарифу
// организации.
func ActivityLog(pool *pg.Pool, tenants tenantport.Tenant, clk clock.Clock, logger *slog.Logger) *activity.Service {
	return activity.New(adminrepo.NewActivity(pool), tenants, clk, logger)
}

// Activity — подписки на activity.recorded (запись в журнал организации) и
// tenant.status.changed (срок хранения по тарифу). Регистрируются до запуска
// шины.
func Activity(s *activity.Service, bus msgbus.Subscriber) (*adminbus.Activity, error) {
	c := adminbus.NewActivity(s, s)
	for _, sub := range c.Subscriptions() {
		if err := bus.Subscribe(sub); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// Health — сводка состояния платформы (R1.7.2): инциденты и окна
// обслуживания в схеме audit, ссылка на дашборд — status.dashboard_url.
func Health(cfg config.Config, pool *pg.Pool, clk clock.Clock) *health.Service {
	return health.New(adminrepo.NewHealth(pool), clk, cfg.Status.DashboardURL)
}

// KeyDestruction — уничтожение ключей организации с записью в журнал аудита
// (R1.5.4; ключи в OpenBao — R2.1.4): шаг tenant_keys саги удаления и
// data replay-deletions.
func KeyDestruction(pool *pg.Pool, clk clock.Clock, vault *baokeys.Store) port.KeyDestruction {
	// Пустой указатель — не пустой интерфейс: без хранилища в OpenBao
	// keyshred получает nil.
	var v keyshred.Vault
	if vault != nil {
		v = vault
	}
	return keyshred.New(pool, adminrepo.NewAuditRepo(pool), clk, v)
}
