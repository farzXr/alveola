package main

import (
	"context"
	"log/slog"
	"strings"

	gatewaybus "alveola/internal/gateway/adapter/bus"
	"alveola/internal/gateway/app/tenantctx"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/schemareg"
)

// kafkaDriver — значение bus.driver: шина на Kafka (R2.2.2), входные потоки —
// топики моста MQTT → Kafka (R2.2.5).
const kafkaDriver = "kafka"

// EventBus — шина событий процесса serve: внутрипроцессная (R0.2.9) или
// Kafka (R2.2.2), по bus.driver. Модули получают из неё публикатор своей
// исходящей таблицы и регистрируют подписки — объявления портов в app от
// драйвера не зависят.
type EventBus interface {
	msgbus.Subscriber
	Publisher(t outbox.Table) (msgbus.Publisher, error)
	// DeadLetters — очередь неразобранных драйвера для конвейера приёма,
	// который читает не из шины: таблица либо топики *.dlq.v1 (R2.2.4).
	DeadLetters() msgbus.DeadLetterSink
	Run(ctx context.Context) error
}

// newEventBus — шина по bus.driver.
func newEventBus(cfg config.Config, pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages,
	logger *slog.Logger) (EventBus, error) {
	if cfg.Bus.Driver != kafkaDriver {
		return inproc.New(pool, clk, inproc.Options{DeadLetters: dlq, Logger: logger, MaxWorkers: cfg.Bus.MaxWorkers})
	}
	opts, err := kafkaOptions(cfg)
	if err != nil {
		return nil, err
	}
	opts.TablePrincipals = kafkaTablePrincipals
	opts.ConsumerPrincipal = kafkaConsumerPrincipal
	opts.DeadLetters = dlq
	opts.Logger = logger
	return kafka.New(pool, clk, opts)
}

// kafkaOptions — подключение к Kafka по конфигурации: шина и переигрывание
// очереди неразобранных (alveola dlq replay).
func kafkaOptions(cfg config.Config) (kafka.Options, error) {
	opts := kafka.Options{
		Brokers:          cfg.Kafka.Brokers,
		Producer:         "alveola/" + version,
		AutoCreateTopics: cfg.Kafka.AutoCreateTopics,
	}
	if cfg.Kafka.CAFile != "" {
		var err error
		if opts.TLS, err = kafka.TLSConfig(cfg.Kafka.CAFile); err != nil {
			return opts, err
		}
	}
	if cfg.Kafka.CredentialsDir != "" {
		opts.Credentials = kafka.FileCredentials(cfg.Kafka.CredentialsDir)
	}
	// Реестр схем (R2.2.3): тело события — Avro с заголовком schema_id;
	// схемы регистрирует задача миграций (alveola migrate schemas).
	if cfg.Kafka.SchemaRegistryURL != "" {
		reg, err := schemareg.New(cfg.Kafka.SchemaRegistryURL, nil)
		if err != nil {
			return opts, err
		}
		opts.Registry = reg
	}
	return opts, nil
}

// kafkaTablePrincipals — принципал Kafka публикатора исходящей таблицы:
// ограниченный контекст — владелец таблицы, у которого право записи в её
// топики (deploy/staging/kafka-users.yaml, R2.2.1).
var kafkaTablePrincipals = map[outbox.Table]string{
	tenantsOutbox:   "tenant-management",
	devicesOutbox:   "device-registry",
	rulesOutbox:     "monitoring-rules",
	ingestionOutbox: "telemetry-ingestion",
	runtimeOutbox:   "device-runtime",
}

// kafkaConsumerPrefixes — принципал подписки по префиксу имени
// потребителя: префикс — тот же, что у права на группы принципала
// (kafka-users.yaml), поэтому подписка с чужим префиксом не получила бы
// и группу.
var kafkaConsumerPrefixes = []struct{ prefix, principal string }{
	{"notification.", "notifications"},
	{"monitoring.", "monitoring-rules"},
	{"telemetry.", "telemetry-ingestion"},
	{"ingestion.", "telemetry-ingestion"},
	{"runtime.", "device-runtime"},
	{"device.", "device-registry"},
	{"provisioning.", "device-provisioning"},
	{"tenant.", "tenant-management"},
	{"identity.", "identity"},
	{"gateway.", "gateway"},
	{"scheduler.", "scheduler"},
	{"admin.", "admin"},
}

func kafkaConsumerPrincipal(consumer string) (string, bool) {
	for _, p := range kafkaConsumerPrefixes {
		if strings.HasPrefix(consumer, p.prefix) {
			return p.principal, true
		}
	}
	return "", false
}

// newGatewayTenantStatus — сброс процессного кэша состояния организации
// на каждой реплике по tenant.status.changed (EN-R2.2b, R2.2.2).
func newGatewayTenantStatus(binder *tenantctx.Binder, bus EventBus) (*gatewaybus.TenantStatus, error) {
	s := gatewaybus.NewTenantStatus(binder)
	if err := bus.Subscribe(s.Subscription()); err != nil {
		return nil, err
	}
	return s, nil
}
