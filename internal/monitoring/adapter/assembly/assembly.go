// Package assembly — сборка модуля Monitoring & Rules, общая у монолита и
// сервиса monitoring (R2.5.4): жизненный цикл тревог с напоминаниями в
// очереди схемы rules, правила с публикацией rules.changed и
// usage.threshold.reached через rules.outbox, подписчики показаний,
// состояния связи и привязок. cmd/ решает, какой процесс её запускает;
// состав и порядок регистрации — один, иначе поведение до и после
// выделения различалось бы.
package assembly

import (
	"log/slog"

	monitoringbus "alveola/internal/monitoring/adapter/bus"
	monitoringjobs "alveola/internal/monitoring/adapter/jobs"
	"alveola/internal/monitoring/adapter/repo"
	monitoringapp "alveola/internal/monitoring/app"
	"alveola/internal/monitoring/app/alertquery"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/app/repeat"
	"alveola/internal/monitoring/app/rules"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
)

// Outbox — исходящая таблица модуля (0030501_rules_schema.sql).
const Outbox = outbox.Table("rules")

// KafkaPrincipal — принципал контекста в Kafka (deploy/staging/kafka-users.yaml):
// чтение telemetry.validated, device.status.changed и
// device.binding.changed, запись alerts.events, rules.changed и
// usage.threshold.reached; группы с префиксом monitoring.
const KafkaPrincipal = "monitoring-rules"

// Bus — шина процесса: подписки и публикатор исходящей таблицы.
type Bus interface {
	msgbus.Subscriber
	Publisher(t outbox.Table) (msgbus.Publisher, error)
}

// NewJobs — очередь заданий модуля в схеме rules (решение Р-3, R0.7.4):
// напоминания по неподтверждённым тревогам. Таблицы — Go-миграция
// 0030502_rules_river.go.
func NewJobs(pool *pg.Pool, logger *slog.Logger) (*jobs.Client, error) {
	return jobs.New(pool, jobs.Config{Schema: "rules", Logger: logger})
}

// Alerts — оценка показаний и жизненный цикл тревог (R0.3.5, R0.7.3):
// один экземпляр на процесс для подписчика показаний и для закрытия
// тревог удалённого правила. События тревог — в rules.outbox;
// исполнитель напоминаний регистрируется в очереди q до её запуска.
func Alerts(pool *pg.Pool, bus Bus, q *jobs.Client, clk clock.Clock) (*alerts.Service, error) {
	events, err := bus.Publisher(Outbox)
	if err != nil {
		return nil, err
	}
	r := repo.New()
	svc := alerts.New(alerts.Deps{Pool: pool, Rules: r, States: r, Alerts: r, Events: events,
		Reminders: repeat.New(q, clk), Clock: clk})
	if err := monitoringjobs.Register(q, svc); err != nil {
		return nil, err
	}
	return svc, nil
}

// Rules — порт модуля (R0.7.1; предел правил — порт Tenant Management,
// принадлежность устройства — Device Identity; в монолите оба в процессе,
// в сервисе — gRPC-клиенты). Создание, изменение и удаление правила
// публикуют rules.changed (R2.5.4) и, при переходе порога занятого,
// usage.threshold.reached (R1.6.5) — оба через rules.outbox.
func Rules(pool *pg.Pool, bus Bus, limits rules.Limits, devices rules.Devices, lifecycle *alerts.Service,
	clk clock.Clock) (port.MonitoringRules, error) {
	r := repo.New()
	events, err := bus.Publisher(Outbox)
	if err != nil {
		return nil, err
	}
	m := rules.New(pool, r, devices, limits, lifecycle, clk)
	m.SetEvents(events)
	return monitoringapp.New(m, alertquery.New(pool, r), lifecycle), nil
}

// Consumers регистрирует подписки модуля (R0.3.5): оценка
// telemetry.validated, тревоги потери связи по device.status.changed и
// проекция площадки устройства по device.binding.changed; сквозная
// гистограмма «приём → тревога» (R0.3.8). Подписки — до запуска шины.
func Consumers(lifecycle *alerts.Service, bus msgbus.Subscriber, clk clock.Clock,
	tel *otel.Telemetry) (*monitoringbus.Consumers, error) {
	consumers, err := monitoringbus.New(lifecycle, clk, tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	for _, s := range consumers.Subscriptions() {
		if err := bus.Subscribe(s); err != nil {
			return nil, err
		}
	}
	return consumers, nil
}
