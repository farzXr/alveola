package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// environ подменяет окружение процесса: тесты выполняются параллельно и
// не зависят от переменных машины, на которой запущены.
func environ(kv ...string) func() []string {
	// pg.dsn обязателен и умолчания не имеет: без базы процесс не
	// поднимается. Тесты, которым он не важен, получают его здесь.
	all := append([]string{"ALVEOLA_PG__DSN=postgres://alveola@localhost/alveola"}, kv...)
	return func() []string { return all }
}

func TestLoad_Defaults(t *testing.T) {
	t.Parallel()
	cfg, err := load(environ("PATH=/usr/bin", "DEV_PG_PORT=5432"))
	require.NoError(t, err, "значений по умолчанию достаточно для запуска в dev")

	assert.Equal(t, "dev", cfg.App.Env)
	assert.NotEmpty(t, cfg.App.InstanceID, "по умолчанию — имя хоста")
	assert.Equal(t, ":8000", cfg.HTTP.Addr)
	assert.Equal(t, ":8001", cfg.HTTP.SupportAddr)
	assert.Equal(t, ":9090", cfg.HTTP.OpsAddr)
	assert.Equal(t, 5*time.Second, cfg.HTTP.ReadHeaderTimeout)
	assert.Equal(t, 30*time.Second, cfg.HTTP.WriteTimeout)
	assert.Equal(t, 20*time.Second, cfg.HTTP.ShutdownTimeout)
	assert.Equal(t, "info", cfg.Log.Level)
	assert.Equal(t, "json", cfg.Log.Format)
	assert.Empty(t, cfg.OTel.Endpoint, "экспорт выключен")
	assert.Equal(t, "alveola", cfg.OTel.ServiceName)
	assert.Empty(t, cfg.Flags.OFREPURL, "flagd не подключён — признаки выключены (R1.8.3)")
	assert.Equal(t, 2*time.Second, cfg.Flags.Timeout)
	assert.Empty(t, cfg.RabbitMQ.URL, "очередь уведомлений — river, пока брокер не задан (R2.4.1)")
	assert.Equal(t, 5, cfg.RabbitMQ.CriticalWorkers)
	assert.Equal(t, 10, cfg.RabbitMQ.DefaultWorkers)
	assert.Empty(t, cfg.GRPC.Addr, "монолит gRPC не обслуживает, пока модуль не выделен (R2.5.1)")
	assert.Equal(t, 5*time.Second, cfg.GRPC.CallTimeout)
	assert.Empty(t, cfg.Services.Notifications, "модуль Notifications — в процессе (R2.5.1)")
	assert.InDelta(t, 1.0, cfg.OTel.SampleRatio, 0)
	assert.Empty(t, cfg.HTTP.TrustedProxies, "X-Forwarded-For не доверяют никому")
	assert.Empty(t, cfg.HTTP.WebDir, "веб-клиент в dev — Vite, приложение его не раздаёт")
	assert.Equal(t, int32(10), cfg.PG.MaxConns)
	assert.Equal(t, 50, cfg.Bus.MaxWorkers, "обработчики шины выдерживают профиль NFR-PERF-4 (R0.10.3)")
	assert.Equal(t, "inproc", cfg.Bus.Driver, "шина Kafka включается конфигурацией окружения (R2.2.2)")
	assert.Empty(t, cfg.Kafka.Brokers)
	assert.Empty(t, cfg.PG.MigrateDSN.Reveal(), "процессу serve DSN владельца не нужен")
	assert.Equal(t, 90*24*time.Hour, cfg.Provisioning.CertificateTTL, "сертификат устройства — 90 суток (FR-17c)")
	assert.Equal(t, "mqtt://localhost:1884", cfg.MQTT.BrokerURL, "слушатель сервисов брокера")
	assert.Equal(t, "alveola-ingestion", cfg.MQTT.Username)
	assert.Empty(t, cfg.MQTT.ClientID, "по умолчанию выводится из app.instance_id")
	assert.Equal(t, "localhost:9000", cfg.CH.Addr)
	assert.Equal(t, "telemetry", cfg.CH.Database, "06, раздел 4.4: база telemetry")
	assert.Equal(t, "alveola", cfg.CH.User)
	assert.Equal(t, "localhost:1025", cfg.SMTP.Addr, "Mailpit локального окружения")
	assert.Equal(t, "none", cfg.SMTP.TLS)
	assert.Equal(t, "localhost:6379", cfg.Redis.Addr)
	assert.Equal(t, 0, cfg.Redis.DB)
	assert.Equal(t, "__Host-sid", cfg.Session.CookieName, "кука сессии контракта (bffSession)")
	assert.Equal(t, 8*time.Hour, cfg.Session.TTL)
	assert.True(t, cfg.Session.Secure)
	assert.Empty(t, cfg.OIDC.RedirectURL, "вход через BFF выключен, пока адрес возврата не задан")
	assert.Equal(t, "http://localhost:8180", cfg.KeycloakAdmin.BaseURL)
	assert.Equal(t, "alveola", cfg.KeycloakAdmin.Realm)
	assert.Equal(t, "alveola-admin", cfg.KeycloakAdmin.ClientID)
	assert.Empty(t, cfg.ObjectStore.Endpoint, "объектное хранилище по умолчанию не настроено")
	assert.True(t, cfg.ObjectStore.TLS, "к хранилищу — по HTTPS")
	assert.Empty(t, cfg.Firmware.Bucket, "сервер OTA по умолчанию выключен")
	assert.Empty(t, cfg.DataLifecycle.Bucket, "выгрузка по умолчанию не настроена")
	assert.Equal(t, 168*time.Hour, cfg.DataLifecycle.ExportTTL)
	assert.Equal(t, 15*time.Minute, cfg.DataLifecycle.LinkTTL)
	assert.Equal(t, 2*time.Minute, cfg.DataLifecycle.QuietPeriod)
	assert.Equal(t, 3, cfg.Firmware.MaxAttempts)
	assert.Equal(t, "http://localhost:3476", cfg.Permify.URL, "HTTP API Permify из deploy/compose")
	assert.Equal(t, "t1", cfg.Permify.Tenant, "арендатор, который Permify создаёт сам")
	assert.Equal(t, 2*time.Second, cfg.Permify.Timeout)
	assert.Equal(t, "embedded", cfg.Authz.Engine, "Permify включается после переноса отношений (R1.3.4)")
}

// Секрет из конфигурации не попадает в сообщение об ошибке валидации.
func TestLoad_ValidationErrorHasNoSecrets(t *testing.T) {
	t.Parallel()
	_, err := load(environ(
		"ALVEOLA_PG__DSN=postgres://alveola:s3cr3t@db/alveola",
		"ALVEOLA_PG__MAX_CONNS=0",
	))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "s3cr3t")
}

// Перечень в переменной окружения — через запятую; число — из строки.
func TestLoad_ListAndNumberFromEnv(t *testing.T) {
	t.Parallel()
	cfg, err := load(environ(
		"ALVEOLA_HTTP__TRUSTED_PROXIES=10.0.0.0/8,192.168.0.0/16",
		"ALVEOLA_OTEL__SAMPLE_RATIO=0.25",
	))
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.0/8", "192.168.0.0/16"}, cfg.HTTP.TrustedProxies)
	assert.InDelta(t, 0.25, cfg.OTel.SampleRatio, 0)
}

// Redis Sentinel (R2.1.4): имя главной и узлы Sentinel — вместе.
func TestLoad_RedisSentinel(t *testing.T) {
	t.Parallel()
	cfg, err := load(environ(
		"ALVEOLA_REDIS__MASTER_NAME=alveola",
		"ALVEOLA_REDIS__SENTINEL_ADDRS=redis-0.redis.data.svc:26379,redis-1.redis.data.svc:26379",
	))
	require.NoError(t, err)
	assert.Equal(t, "alveola", cfg.Redis.MasterName)
	assert.Equal(t, []string{"redis-0.redis.data.svc:26379", "redis-1.redis.data.svc:26379"}, cfg.Redis.SentinelAddrs)
}

// Порядок источников: значения по умолчанию → файл → окружение; каждый
// следующий перекрывает предыдущий только в тех ключах, которые задаёт.
func TestLoad_SourcePriority(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "alveola.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`
http:
  addr: ":18000"
  write_timeout: 45s
log:
  level: debug
`), 0o600))

	cfg, err := load(environ(
		FileEnv+"="+path,
		"ALVEOLA_LOG__LEVEL=warn",
		"ALVEOLA_HTTP__READ_HEADER_TIMEOUT=2s",
	))
	require.NoError(t, err)

	assert.Equal(t, ":18000", cfg.HTTP.Addr, "файл перекрывает умолчание")
	assert.Equal(t, 45*time.Second, cfg.HTTP.WriteTimeout, "файл перекрывает умолчание")
	assert.Equal(t, "warn", cfg.Log.Level, "окружение перекрывает файл")
	assert.Equal(t, 2*time.Second, cfg.HTTP.ReadHeaderTimeout,
		"одинарное подчёркивание — часть имени ключа")
	assert.Equal(t, ":8001", cfg.HTTP.SupportAddr, "не заданное ни файлом, ни окружением — умолчание")
}

// Fail-fast: любая невалидная конфигурация — ошибка Load, а не процесс,
// который поднимется и упадёт позже.
func TestLoad_FailFast(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		env     []string
		invalid bool   // ошибка валидации (errors.Is(err, ErrInvalid))
		want    string // фрагмент сообщения
	}{
		{"неизвестное окружение", []string{"ALVEOLA_APP__ENV=qa"}, true, "app.env: допустимые значения: dev staging prod"},
		{"адрес без порта", []string{"ALVEOLA_HTTP__ADDR=localhost"}, true, "http.addr: ожидается адрес"},
		{"порт вне диапазона", []string{"ALVEOLA_HTTP__OPS_ADDR=:70000"}, true, "http.ops_addr: ожидается адрес"},
		{"совпадающие слушатели", []string{"ALVEOLA_HTTP__SUPPORT_ADDR=:8000"}, true, "http.support_addr: не должно совпадать"},
		{"нулевой таймаут", []string{"ALVEOLA_HTTP__READ_HEADER_TIMEOUT=0s"}, true, "http.read_header_timeout: должно быть больше 0"},
		{"пустой обязательный ключ", []string{"ALVEOLA_HTTP__PUBLIC_BASE_URL="}, true, "http.public_base_url: обязательное значение"},
		{"не URL", []string{"ALVEOLA_HTTP__PUBLIC_BASE_URL=api.alveola"}, true, "http.public_base_url: ожидается абсолютный URL"},
		{"формат журнала", []string{"ALVEOLA_LOG__FORMAT=xml"}, true, "log.format: допустимые значения: json text"},
		{"доля выборки больше 1", []string{"ALVEOLA_OTEL__SAMPLE_RATIO=1.5"}, true, "otel.sample_ratio: должно быть не больше 1"},
		{"адрес Collector не URL", []string{"ALVEOLA_OTEL__ENDPOINT=collector"}, true, "otel.endpoint: ожидается абсолютный URL"},
		{"доверенная сеть не CIDR", []string{"ALVEOLA_HTTP__TRUSTED_PROXIES=10.0.0.0/8,10.1.2.3"}, true, "http.trusted_proxies[1]: ожидается сеть"},
		{"каталог веб-клиента не существует", []string{"ALVEOLA_HTTP__WEB_DIR=/nonexistent/dist"}, true, "http.web_dir: ожидается существующий каталог"},
		{"пустой DSN", []string{"ALVEOLA_PG__DSN="}, true, "pg.dsn: обязательное значение"},
		{"размер пула", []string{"ALVEOLA_PG__MAX_CONNS=0"}, true, "pg.max_conns: должно быть не меньше 1"},
		{"обработчики шины", []string{"ALVEOLA_BUS__MAX_WORKERS=0"}, true, "bus.max_workers: должно быть не меньше 1"},
		{"неизвестная шина", []string{"ALVEOLA_BUS__DRIVER=nats"}, true, "bus.driver: допустимые значения: inproc kafka"},
		{"шина Kafka без брокеров", []string{"ALVEOLA_BUS__DRIVER=kafka"}, true, "kafka.brokers: обязательно при bus.driver=kafka"},
		{"адрес брокера Kafka без порта", []string{"ALVEOLA_BUS__DRIVER=kafka", "ALVEOLA_KAFKA__BROKERS=kafka"}, true, "kafka.brokers[0]: ожидается адрес вида host:port"},
		{"шина Kafka без TLS и SASL вне dev", []string{"ALVEOLA_APP__ENV=staging", "ALVEOLA_SESSION__COOKIE_NAME=sid",
			"ALVEOLA_BUS__DRIVER=kafka", "ALVEOLA_KAFKA__BROKERS=kafka:9093"}, true, "kafka.ca_file, kafka.credentials_dir: обязательны вне dev"},
		{"шина Kafka без реестра схем вне dev", []string{"ALVEOLA_APP__ENV=staging", "ALVEOLA_SESSION__COOKIE_NAME=sid",
			"ALVEOLA_BUS__DRIVER=kafka", "ALVEOLA_KAFKA__BROKERS=kafka:9093", "ALVEOLA_KAFKA__CA_FILE=/ca.crt",
			"ALVEOLA_KAFKA__CREDENTIALS_DIR=/creds"}, true, "kafka.schema_registry_url: обязательно вне dev"},
		{"адрес реестра схем не http", []string{"ALVEOLA_KAFKA__SCHEMA_REGISTRY_URL=registry:8080"}, true, "kafka.schema_registry_url"},
		{"автосоздание топиков вне dev", []string{"ALVEOLA_APP__ENV=staging", "ALVEOLA_SESSION__COOKIE_NAME=sid",
			"ALVEOLA_KAFKA__AUTO_CREATE_TOPICS=true"}, true, "kafka.auto_create_topics: только dev"},
		{"издатель OIDC не URL", []string{"ALVEOLA_OIDC__ISSUER_URL=keycloak/realms/alveola", "ALVEOLA_OIDC__CLIENT_ID=alveola-bff"}, true, "oidc.issuer_url: ожидается абсолютный URL"},
		{"издатель OIDC без клиента", []string{"ALVEOLA_OIDC__ISSUER_URL=http://localhost:8180/realms/alveola"}, true, "oidc.client_id: обязательное значение, если задано IssuerURL"},
		{"одна область дважды", []string{"ALVEOLA_OIDC__ISSUER_URL=http://kc/realms/a", "ALVEOLA_OIDC__CLIENT_ID=c",
			"ALVEOLA_OIDC__PLATFORM_ISSUER_URL=http://kc/realms/a", "ALVEOLA_OIDC__PLATFORM_CLIENT_ID=p"}, true, "oidc.platform_issuer_url: не должно совпадать с IssuerURL"},
		{"ключ шифрования не base64", []string{"ALVEOLA_CRYPTO__MASTER_KEY=не-ключ"}, true, "crypto.master_key: ожидается ключ AES-256"},
		{"ключ шифрования короче 32 байт", []string{"ALVEOLA_CRYPTO__MASTER_KEY=AAAAAAAAAAAAAAAAAAAAAA=="}, true, "crypto.master_key: ожидается ключ AES-256"},
		{"ключ имитовставки не base64", []string{"ALVEOLA_CRYPTO__HMAC_KEY=не-ключ"}, true, "crypto.hmac_key: ожидается ключ HMAC-SHA256"},
		{"ключ имитовставки короче 32 байт", []string{"ALVEOLA_CRYPTO__HMAC_KEY=AAAAAAAAAAAAAAAAAAAAAA=="}, true, "crypto.hmac_key: ожидается ключ HMAC-SHA256"},
		{"секрет токенов устройств (удалён в R1.1.4)", []string{"ALVEOLA_MQTT__DEVICE_TOKEN_SECRET=alveola-dev-device-token-secret-0001"}, false, "device_token_secret"},
		{"адрес брокера не URL", []string{"ALVEOLA_MQTT__BROKER_URL=брокер"}, true, "mqtt.broker_url: ожидается абсолютный URL"},
		{"адрес ClickHouse без порта", []string{"ALVEOLA_CH__ADDR=clickhouse"}, true, "ch.addr: ожидается адрес вида host:port"},
		{"имя базы ClickHouse с точкой", []string{"ALVEOLA_CH__DATABASE=tele.metry"}, true, "ch.database: ожидается имя из латинских букв"},
		{"адрес SMTP без порта", []string{"ALVEOLA_SMTP__ADDR=mail"}, true, "smtp.addr: ожидается адрес вида host:port"},
		{"отправитель не адрес почты", []string{"ALVEOLA_SMTP__FROM=alveola"}, true, "smtp.from: ожидается адрес электронной почты"},
		{"режим TLS", []string{"ALVEOLA_SMTP__TLS=ssl"}, true, "smtp.tls: допустимые значения: none starttls tls"},
		{"SMTP без шифрования в prod", []string{"ALVEOLA_APP__ENV=prod", "ALVEOLA_SMTP__TLS=none"}, true, "smtp.tls: в prod допустимы starttls и tls"},
		{"адрес Redis без порта", []string{"ALVEOLA_REDIS__ADDR=redis"}, true, "redis.addr: ожидается адрес вида host:port"},
		{"номер базы Redis", []string{"ALVEOLA_REDIS__DB=16"}, true, "redis.db: должно быть не больше 15"},
		{"Sentinel без имени главной", []string{"ALVEOLA_REDIS__SENTINEL_ADDRS=s:26379"}, true, "redis.master_name: обязательное значение, если задано SentinelAddrs"},
		{"имя главной без Sentinel", []string{"ALVEOLA_REDIS__MASTER_NAME=alveola"}, true, "redis.sentinel_addrs: обязательное значение, если задано MasterName"},
		{"узел Sentinel без порта", []string{"ALVEOLA_REDIS__MASTER_NAME=alveola", "ALVEOLA_REDIS__SENTINEL_ADDRS=s"}, true, "redis.sentinel_addrs[0]: ожидается адрес вида host:port"},
		{"срок сессии больше 10 ч", []string{"ALVEOLA_SESSION__TTL=12h"}, true, "session.ttl: должно быть не больше 10h"},
		{"кука без Secure вне dev", []string{"ALVEOLA_APP__ENV=staging", "ALVEOLA_SESSION__SECURE=false", "ALVEOLA_SESSION__COOKIE_NAME=sid"}, true, "session.secure: false допустимо только в dev"},
		{"кука __Host- без Secure", []string{"ALVEOLA_SESSION__SECURE=false"}, true, "session.cookie_name: имя с префиксом __Host- требует session.secure=true"},
		{"адрес возврата без секрета", []string{"ALVEOLA_OIDC__REDIRECT_URL=http://localhost:5173/api/v1/auth/callback"}, true, "oidc.client_secret: обязательное значение, если задано RedirectURL"},
		{"секрет без адреса возврата", []string{"ALVEOLA_OIDC__CLIENT_SECRET=s"}, true, "oidc.redirect_url: обязательное значение, если задано ClientSecret"},
		{"адрес возврата консоли без секрета", []string{"ALVEOLA_OIDC__PLATFORM_REDIRECT_URL=http://localhost:8001/api/v1/auth/callback"}, true, "oidc.platform_client_secret: обязательное значение, если задано PlatformRedirectURL"},
		{"секрет консоли без адреса возврата", []string{"ALVEOLA_OIDC__PLATFORM_CLIENT_SECRET=s"}, true, "oidc.platform_redirect_url: обязательное значение, если задано PlatformClientSecret"},
		{"адрес Keycloak не URL", []string{"ALVEOLA_KEYCLOAK_ADMIN__BASE_URL=keycloak"}, true, "keycloak_admin.base_url: ожидается абсолютный URL"},
		{"ключ VAPID без закрытого и контакта", []string{"ALVEOLA_WEBPUSH__VAPID_PUBLIC_KEY=BIYS"}, true, "webpush: vapid_public_key, vapid_private_key и subject задаются вместе"},
		{"контакт VAPID не mailto/https", []string{"ALVEOLA_WEBPUSH__VAPID_PUBLIC_KEY=a", "ALVEOLA_WEBPUSH__VAPID_PRIVATE_KEY=b",
			"ALVEOLA_WEBPUSH__SUBJECT=ops@alveola.ru"}, true, "webpush.subject: ожидается mailto: или https:"},
		{"проект RuStore Push без сервисного токена", []string{"ALVEOLA_RUSTORE_PUSH__PROJECT_ID=p"}, true, "rustore_push: project_id и service_token задаются вместе"},
		{"адрес API FCM не URL", []string{"ALVEOLA_FCM__BASE_URL=fcm"}, true, "fcm.base_url: ожидается абсолютный URL"},
		{"точка входа устройств без сертификата", []string{"ALVEOLA_PROVISIONING__ADDR=:8443"}, true, "provisioning.cert_file: обязательное значение, если задано Addr"},
		{"точка входа устройств без наборов доверия", []string{"ALVEOLA_PROVISIONING__ADDR=:8443", "ALVEOLA_PROVISIONING__CERT_FILE=c",
			"ALVEOLA_PROVISIONING__KEY_FILE=k"}, true, "provisioning.factory_ca_file: обязательное значение, если задано Addr"},
		{"PROXY без доверенных сетей", []string{"ALVEOLA_PROVISIONING__ADDR=:8443", "ALVEOLA_PROVISIONING__CERT_FILE=c",
			"ALVEOLA_PROVISIONING__KEY_FILE=k", "ALVEOLA_PROVISIONING__FACTORY_CA_FILE=f", "ALVEOLA_PROVISIONING__DEVICE_CA_FILE=d",
			"ALVEOLA_PROVISIONING__PROXY_PROTOCOL=true"}, true, "provisioning.proxy_protocol: нужен http.trusted_proxies"},
		{"срок сертификата устройства больше 90 суток", []string{"ALVEOLA_PROVISIONING__CERTIFICATE_TTL=2161h"}, true, "provisioning.certificate_ttl: должно быть не больше 2160h"},
		{"точка входа без центра", []string{"ALVEOLA_PROVISIONING__ADDR=:8443", "ALVEOLA_PROVISIONING__CERT_FILE=c",
			"ALVEOLA_PROVISIONING__KEY_FILE=k", "ALVEOLA_PROVISIONING__FACTORY_CA_FILE=f", "ALVEOLA_PROVISIONING__DEVICE_CA_FILE=d"},
			true, "provisioning.ca_url: обязательное значение, если задано Addr"},
		{"точка входа без API брокера", []string{"ALVEOLA_PROVISIONING__ADDR=:8443", "ALVEOLA_PROVISIONING__CERT_FILE=c",
			"ALVEOLA_PROVISIONING__KEY_FILE=k", "ALVEOLA_PROVISIONING__FACTORY_CA_FILE=f", "ALVEOLA_PROVISIONING__DEVICE_CA_FILE=d"},
			true, "provisioning.broker_api_url: обязательное значение, если задано Addr"},
		{"запрет при отзыве короче 90 с", []string{"ALVEOLA_PROVISIONING__REVOCATION_BAN_TTL=60s"}, true,
			"provisioning.revocation_ban_ttl: должно быть не меньше 90s"},
		{"окно перекрытия ротации больше 14 суток", []string{"ALVEOLA_PROVISIONING__ROTATION_OVERLAP=337h"}, true,
			"provisioning.rotation_overlap: должно быть не больше 336h"},
		{"точка входа на адресе клиентского API", []string{"ALVEOLA_PROVISIONING__ADDR=:8000", "ALVEOLA_PROVISIONING__CERT_FILE=c",
			"ALVEOLA_PROVISIONING__KEY_FILE=k", "ALVEOLA_PROVISIONING__FACTORY_CA_FILE=f", "ALVEOLA_PROVISIONING__DEVICE_CA_FILE=d"},
			true, "provisioning.addr: совпадает с адресом другого слушателя"},
		{"адрес хранилища без порта", []string{"ALVEOLA_OBJECTSTORE__ENDPOINT=s3.ru-1.storage.selcloud.ru"}, true,
			"objectstore.endpoint: ожидается адрес вида host:port"},
		{"хранилище без ключа", []string{"ALVEOLA_OBJECTSTORE__ENDPOINT=localhost:9100"}, true,
			"objectstore.access_key: обязательное значение, если задано Endpoint"},
		{"хранилище без TLS вне dev", []string{"ALVEOLA_APP__ENV=staging", "ALVEOLA_OBJECTSTORE__ENDPOINT=s3:443",
			"ALVEOLA_OBJECTSTORE__ACCESS_KEY=a", "ALVEOLA_OBJECTSTORE__SECRET_KEY=s", "ALVEOLA_OBJECTSTORE__TLS=false"}, true,
			"objectstore.tls: false допустимо только в dev"},
		{"бакет прошивок без хранилища", []string{"ALVEOLA_FIRMWARE__BUCKET=alveola-firmware"}, true,
			"firmware.bucket: нужен objectstore.endpoint"},
		{"попыток загрузки образа больше 10", []string{"ALVEOLA_FIRMWARE__MAX_ATTEMPTS=11"}, true,
			"firmware.max_attempts: должно быть не больше 10"},
		{"бакет выгрузок без хранилища", []string{"ALVEOLA_DATALIFECYCLE__BUCKET=alveola-exports"}, true,
			"datalifecycle.bucket: нужен objectstore.endpoint"},
		{"архив выгрузки дольше 30 суток", []string{"ALVEOLA_DATALIFECYCLE__EXPORT_TTL=721h"}, true,
			"datalifecycle.export_ttl: должно быть не больше"},
		{"ссылка на архив дольше суток", []string{"ALVEOLA_DATALIFECYCLE__LINK_TTL=25h"}, true,
			"datalifecycle.link_ttl: должно быть не больше"},
		{"адрес Permify не URL", []string{"ALVEOLA_PERMIFY__URL=permify:3476"}, true, "permify.url: ожидается адрес http:// или https://"},
		{"пустой арендатор Permify", []string{"ALVEOLA_PERMIFY__TENANT="}, true, "permify.tenant: обязательное значение"},
		{"срок обращения к Permify больше 30 с", []string{"ALVEOLA_PERMIFY__TIMEOUT=1m"}, true, "permify.timeout: должно быть не больше 30s"},
		{"неизвестная реализация авторизации", []string{"ALVEOLA_AUTHZ__ENGINE=spicedb"}, true, "authz.engine: допустимые значения: embedded permify"},
		{"Permify без ключа вне dev", []string{"ALVEOLA_APP__ENV=staging", "ALVEOLA_AUTHZ__ENGINE=permify"}, true, "permify.token: обязательно вне dev"},
		{"короткий ключ вебхука Alertmanager", []string{"ALVEOLA_STATUS__WEBHOOK_TOKEN=short"}, true, "status.webhook_token: длина не меньше 32"},
		{"ссылка на дашборд не http", []string{"ALVEOLA_STATUS__DASHBOARD_URL=grafana/d/alveola"}, true, "status.dashboard_url: ожидается адрес http:// или https://"},
		{"адрес flagd не URL", []string{"ALVEOLA_FLAGS__OFREP_URL=flagd:8016"}, true, "flags.ofrep_url: ожидается адрес http:// или https://"},
		{"оценка признака дольше 10 с", []string{"ALVEOLA_FLAGS__TIMEOUT=11s"}, true, "flags.timeout: должно быть не больше 10s"},
		{"брокер уведомлений не AMQP", []string{"ALVEOLA_RABBITMQ__URL=http://rabbitmq:15672", "ALVEOLA_RABBITMQ__USERNAME=u"}, true,
			"rabbitmq.url: ожидается amqp:// или amqps://"},
		{"брокер уведомлений без TLS вне dev", []string{"ALVEOLA_APP__ENV=staging", "ALVEOLA_RABBITMQ__URL=amqp://rabbitmq:5672/alveola",
			"ALVEOLA_RABBITMQ__USERNAME=u"}, true, "rabbitmq.url: amqp:// без TLS допустим только в dev"},
		{"брокер уведомлений без пользователя", []string{"ALVEOLA_RABBITMQ__URL=amqp://localhost:5672/"}, true,
			"rabbitmq.username: обязательно при rabbitmq.url"},
		{"объявление топологии в prod", []string{"ALVEOLA_APP__ENV=prod", "ALVEOLA_SMTP__TLS=tls",
			"ALVEOLA_RABBITMQ__URL=amqps://rabbitmq:5671/alveola", "ALVEOLA_RABBITMQ__USERNAME=u", "ALVEOLA_RABBITMQ__DECLARE_TOPOLOGY=true"},
			true, "rabbitmq.declare_topology: в prod топологию объявляет оператор"},
		{"пул критической очереди пуст", []string{"ALVEOLA_RABBITMQ__CRITICAL_WORKERS=0"}, true,
			"rabbitmq.critical_workers: должно быть не меньше 1"},
		{"длительность не разбирается", []string{"ALVEOLA_HTTP__WRITE_TIMEOUT=долго"}, false, "http.write_timeout"},
		{"опечатка в имени ключа", []string{"ALVEOLA_HTTP__ADR=:8000"}, false, "adr"},
		{"нет файла конфигурации", []string{FileEnv + "=/nonexistent/alveola.yaml"}, false, "файл конфигурации"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := load(environ(tc.env...))
			require.Error(t, err)
			assert.Equal(t, tc.invalid, errors.Is(err, ErrInvalid), "вид ошибки: %v", err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// Шина Kafka в dev — без TLS и SASL (брокер deploy/compose, R2.2.2); список
// брокеров — через запятую.
func TestLoad_KafkaDev(t *testing.T) {
	t.Parallel()
	cfg, err := load(environ("ALVEOLA_BUS__DRIVER=kafka", "ALVEOLA_KAFKA__BROKERS=localhost:9092,localhost:9192"))
	require.NoError(t, err)
	assert.Equal(t, "kafka", cfg.Bus.Driver)
	assert.Equal(t, []string{"localhost:9092", "localhost:9192"}, cfg.Kafka.Brokers)
	assert.Empty(t, cfg.Kafka.CAFile)
	assert.Empty(t, cfg.Kafka.CredentialsDir)
	assert.Empty(t, cfg.Kafka.SchemaRegistryURL)

	cfg, err = load(environ("ALVEOLA_BUS__DRIVER=kafka", "ALVEOLA_KAFKA__BROKERS=localhost:9092",
		"ALVEOLA_KAFKA__SCHEMA_REGISTRY_URL=http://localhost:8081"))
	require.NoError(t, err)
	assert.Equal(t, "http://localhost:8081", cfg.Kafka.SchemaRegistryURL)
}

// Все нарушения перечисляются одной ошибкой.
func TestLoad_ReportsAllProblems(t *testing.T) {
	t.Parallel()
	_, err := load(environ("ALVEOLA_APP__ENV=qa", "ALVEOLA_LOG__LEVEL=trace"))
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Len(t, verr.Problems, 2)
}

func TestEnvKey(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"ALVEOLA_PG__DSN":                   "pg.dsn",
		"ALVEOLA_HTTP__READ_HEADER_TIMEOUT": "http.read_header_timeout",
		"ALVEOLA_OIDC__PLATFORM_CLIENT_ID":  "oidc.platform_client_id",
		FileEnv:                             "",
	}
	for name, want := range cases {
		got, _ := envKey(name, "x")
		assert.Equal(t, want, got, name)
	}
}

// .env.example — шаблон локального окружения: значения из него проходят
// загрузку конфигурации. Новый раздел добавляется и в структуру, и в
// шаблон (00-conventions.md, раздел 5); неизвестный ключ в шаблоне
// уронил бы загрузку (ErrorUnused).
func TestLoad_EnvExample(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", ".env.example"))
	require.NoError(t, err)
	var kv []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ALVEOLA_") {
			continue
		}
		// Комментарий в строке — как в оболочке: после пробела и «#».
		if i := strings.Index(line, " #"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		kv = append(kv, line)
	}
	cfg, err := load(func() []string { return kv })
	require.NoError(t, err)
	assert.NotEmpty(t, cfg.Crypto.MasterKey.Reveal())
	assert.NotEmpty(t, cfg.Crypto.HMACKey.Reveal())
	assert.NotEmpty(t, cfg.OIDC.IssuerURL)
	assert.NotEmpty(t, cfg.OIDC.PlatformIssuerURL)
	assert.NotEmpty(t, cfg.Provisioning.CAProvisionerKeyFile)
	assert.NotEmpty(t, cfg.MQTT.Password.Reveal())
	assert.NotEmpty(t, cfg.CH.Password.Reveal())
	assert.Equal(t, "localhost:1025", cfg.SMTP.Addr)
	assert.NotEmpty(t, cfg.OIDC.ClientSecret.Reveal())
	assert.Equal(t, "http://localhost:5173/api/v1/auth/callback", cfg.OIDC.RedirectURL, "вход через прокси Vite")
	assert.NotEmpty(t, cfg.OIDC.PlatformClientSecret.Reveal())
	assert.Equal(t, "http://localhost:8001/api/v1/auth/callback", cfg.OIDC.PlatformRedirectURL, "консоль — на своём слушателе")
	assert.Equal(t, "localhost:6379", cfg.Redis.Addr)
	assert.NotEmpty(t, cfg.KeycloakAdmin.ClientSecret.Reveal())
	assert.NotEmpty(t, cfg.WebPush.VAPIDPublicKey, "канал push включён в dev (R0.8.6)")
	assert.NotEmpty(t, cfg.WebPush.VAPIDPrivateKey.Reveal())
	assert.Equal(t, "localhost:9100", cfg.ObjectStore.Endpoint, "RustFS локального окружения (R1.2.1)")
	assert.Equal(t, "alveola-firmware", cfg.Firmware.Bucket)
	assert.NotEmpty(t, cfg.Status.WebhookToken.Reveal(), "вебхук Alertmanager стенда dev (R1.7.2)")
	assert.Equal(t, "http://localhost:3000/d/alveola-modules", cfg.Status.DashboardURL)
	assert.Equal(t, "http://localhost:8016", cfg.Flags.OFREPURL, "flagd локального окружения (R1.8.3)")
	assert.Equal(t, "amqp://localhost:5672/", cfg.RabbitMQ.URL, "RabbitMQ локального окружения (R2.4.1)")
	assert.True(t, cfg.RabbitMQ.DeclareTopology)
	assert.NotEmpty(t, cfg.RabbitMQ.Password.Reveal())
}

// Адрес сервиса — host:port: схема или пустой порт дали бы отказ не при
// запуске, а на первом вызове (R2.5.1).
func TestLoad_ServiceAddress(t *testing.T) {
	t.Parallel()
	cfg, err := load(environ("ALVEOLA_SERVICES__NOTIFICATIONS=notification.notifications.svc:8090",
		"ALVEOLA_GRPC__ADDR=:8090"))
	require.NoError(t, err)
	assert.Equal(t, "notification.notifications.svc:8090", cfg.Services.Notifications)
	assert.Equal(t, ":8090", cfg.GRPC.Addr)

	_, err = load(environ("ALVEOLA_SERVICES__NOTIFICATIONS=http://notification:8090"))
	require.ErrorContains(t, err, "services.notifications")
}

// Ключи сервисов телеметрии (R2.5.3): составные имена через одиночное
// подчёркивание, признак конвейера — булев.
func TestLoad_TelemetryServices(t *testing.T) {
	t.Parallel()
	cfg, err := load(environ("ALVEOLA_SERVICES__TELEMETRY_AGGREGATION=telemetry-aggregation.telemetry.svc:8090",
		"ALVEOLA_SERVICES__TELEMETRY_INGESTION=true", "ALVEOLA_SERVICES__DEVICES=alveola.alveola.svc:8090",
		"ALVEOLA_SERVICES__MONITORING=alveola.alveola.svc:8090"))
	require.NoError(t, err)
	assert.Equal(t, "telemetry-aggregation.telemetry.svc:8090", cfg.Services.TelemetryAggregation)
	assert.True(t, cfg.Services.TelemetryIngestion)
	assert.Equal(t, "alveola.alveola.svc:8090", cfg.Services.Devices)
	assert.Equal(t, "alveola.alveola.svc:8090", cfg.Services.Monitoring)

	_, err = load(environ("ALVEOLA_SERVICES__TELEMETRY_AGGREGATION=telemetry-aggregation"))
	require.ErrorContains(t, err, "services.telemetry_aggregation")
}

// Адрес Device Runtime (R2.5.4): составной ключ device_runtime.
func TestLoad_DeviceRuntimeService(t *testing.T) {
	t.Parallel()
	cfg, err := load(environ("ALVEOLA_SERVICES__DEVICE_RUNTIME=device-runtime.devices.svc:8090",
		"ALVEOLA_SERVICES__MONITORING=monitoring.monitoring-rules.svc:8090"))
	require.NoError(t, err)
	assert.Equal(t, "device-runtime.devices.svc:8090", cfg.Services.DeviceRuntime)
	assert.Equal(t, "monitoring.monitoring-rules.svc:8090", cfg.Services.Monitoring)

	_, err = load(environ("ALVEOLA_SERVICES__DEVICE_RUNTIME=device-runtime"))
	require.ErrorContains(t, err, "services.device_runtime")
}

// Сервису агрегации PostgreSQL не нужен (R2.5.3): без pg.dsn он
// запускается, а нарушения других разделов по-прежнему отказ.
func TestLoadWithout_SkipsSection(t *testing.T) {
	t.Parallel()
	bare := func(kv ...string) func() []string { return func() []string { return kv } }
	_, err := load(bare())
	require.ErrorContains(t, err, "pg.dsn")
	cfg, err := loadWithout(bare("ALVEOLA_CH__DATABASE=telemetry"), "pg")
	require.NoError(t, err)
	assert.Equal(t, "telemetry", cfg.CH.Database)
	_, err = loadWithout(bare("ALVEOLA_SERVICES__TELEMETRY_AGGREGATION=telemetry-aggregation"), "pg")
	require.ErrorContains(t, err, "services.telemetry_aggregation")
	assert.NotContains(t, err.Error(), "pg.dsn")
}
