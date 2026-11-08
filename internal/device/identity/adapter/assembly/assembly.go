// Package assembly — сборка модуля Device Identity из его адаптеров
// (R2.5.5): одна на процесс serve монолита и на выделенный сервис devices
// (cmd/devices). Модуль собирается из внутренних пакетов, недоступных
// снаружи (depguard), поэтому сборка — здесь, а cmd/ только выбирает:
// модуль в процессе или клиент сервиса.
package assembly

import (
	"log/slog"

	devicebus "alveola/internal/device/identity/adapter/bus"
	devicerepo "alveola/internal/device/identity/adapter/repo"
	deviceapp "alveola/internal/device/identity/app"
	"alveola/internal/device/identity/app/binding"
	"alveola/internal/device/identity/app/bound"
	"alveola/internal/device/identity/app/claim"
	"alveola/internal/device/identity/app/diagnostics"
	"alveola/internal/device/identity/app/interval"
	"alveola/internal/device/identity/app/relations"
	"alveola/internal/device/identity/app/tenantstatus"
	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/authz/permify/graph"
	"alveola/internal/platform/authz/permify/relpub"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
)

// Outbox — исходящая таблица модулей устройств (0030201_devices_schema.sql):
// события привязки, отзыва и компрометации, отношения движка
// авторизации.
const Outbox = relations.Outbox

// KafkaPrincipal — принципал Device Identity в Kafka
// (deploy/staging/kafka-users.yaml): запись топиков devices.outbox, группы
// с префиксом device.
const KafkaPrincipal = "device-registry"

// ProvisioningPrincipal — принципал Device Provisioning: группы с
// префиксом provisioning. (отзыв по device.binding.changed).
const ProvisioningPrincipal = "device-provisioning"

// Bus — шина процесса: подписки и публикатор исходящей таблицы.
type Bus interface {
	msgbus.Subscriber
	Publisher(t outbox.Table) (msgbus.Publisher, error)
}

// Registry — реестр без привязки по коду (R0.3.2): разрешение устройства,
// карточка и перечень, принадлежность для решений о доступе. Здесь же
// регистрируется публикатор devices.outbox: события привязки, записанные
// служебной подкомандой, передаёт подписчикам шина процесса.
func Registry(pool *pg.Pool, bus Bus) (*deviceapp.Service, error) {
	if _, err := bus.Publisher(Outbox); err != nil {
		return nil, err
	}
	return deviceapp.New(pool, devicerepo.NewDeviceRepo(), nil), nil
}

// Binding — привязка по коду (R0.5.2): статус организации, предел
// устройств и площадка — из порта модуля tenant, событие BOUND — в
// devices.outbox, коды — имитовставкой с ключом crypto.hmac_key; попытки
// ограничиваются по устройству и по пользователю, организации и адресу
// (R0.5.3). Подписка device.compromised блокирует устройство, сертификат
// которого отозван как скомпрометированный (R1.6.2).
func Binding(cfg config.Config, pool *pg.Pool, bus Bus, tenants binding.Tenants, limiter *ratelimit.Limiter,
	clk clock.Clock, logger *slog.Logger) (*binding.Manager, error) {
	mac, err := crypto.MACFromConfig(cfg.Crypto)
	if err != nil {
		return nil, err
	}
	events, err := bus.Publisher(Outbox)
	if err != nil {
		return nil, err
	}
	// Отношения движка авторизации (R1.3.2) — в ту же таблицу; публикует их
	// отдельный процесс alveola outbox-publisher device.
	writer, err := relation.NewWriter(Outbox, clk)
	if err != nil {
		return nil, err
	}
	repo := devicerepo.NewDeviceRepo()
	attempts := claim.New(pool, repo, limiter, clk, logger)
	m := binding.New(pool, repo, tenants, events, writer, mac, attempts, clk)
	if err := bus.Subscribe(devicebus.NewCompromised(m).Subscription()); err != nil {
		return nil, err
	}
	return m, nil
}

// Devices — порт реестра целиком (R0.5.2, R1.4.4): привязка по коду,
// карточка и перечень, поиск по серийному номеру для консоли поддержки —
// реестр, сертификат (certs; nil — выпуск выключен, без сертификата),
// организация и отказы обработки (роль alveola_dlq_reader).
func Devices(pool *pg.Pool, b *binding.Manager, tenants diagnostics.Tenants, certs diagnostics.Certificates,
	dlq *msgbus.FailedMessages, clk clock.Clock) *deviceapp.Service {
	repo := devicerepo.NewDeviceRepo()
	return deviceapp.New(pool, repo, b, deviceapp.WithDiagnostics(diagnostics.New(pool, repo, certs, dlq, tenants, clk)))
}

// Commands — подписчик device.command.changed (R1.2.3): запрошенный и
// подтверждённый интервал в карточке устройства.
func Commands(pool *pg.Pool, bus Bus) (*devicebus.Commands, error) {
	c := devicebus.NewCommands(interval.New(pool, devicerepo.NewDeviceRepo()))
	if err := bus.Subscribe(c.Subscription()); err != nil {
		return nil, err
	}
	return c, nil
}

// TenantStatus — подписчик tenant.status.changed (R0.4.4): статус
// организации в строках её устройств (И-4).
func TenantStatus(pool *pg.Pool, bus Bus) (*devicebus.TenantStatus, error) {
	c := devicebus.NewTenantStatus(tenantstatus.New(pool, devicerepo.NewDeviceRepo()))
	if err := bus.Subscribe(c.Subscription()); err != nil {
		return nil, err
	}
	return c, nil
}

// Bound — привязанные устройства всех организаций для засева индекса
// обхода Device Runtime (R2.5.5, И-8 у владельца схемы).
func Bound(pool *pg.Pool) *bound.Service { return bound.New(pool, devicerepo.NewDeviceRepo()) }

// RelationPublisher — публикатор отношений devices.outbox (R1.3.2): тип
// device, аренда записей ролью И-23, сверка реестра с движком (R1.3.4).
// Запускают devices outbox-publisher (R2.5.6) и alveola outbox-publisher
// device.
var RelationPublisher = relpub.Spec{
	Table: Outbox, Entities: []string{permify.TypeDevice}, Role: pg.RoleDevicesPublisher,
	Check: func(pool *pg.Pool, g *graph.Reader, w *relation.Writer, logger *slog.Logger) outbox.Check {
		c := relations.New(pool, devicerepo.NewDeviceRepo(), g, w, logger)
		return outbox.Check{Name: relations.CheckName, Run: c.Run}
	},
}
