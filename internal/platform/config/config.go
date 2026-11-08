package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	env "github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
)

// Имена переменных окружения (00-conventions.md, раздел 5).
const (
	// EnvPrefix — префикс переменных, которые читает приложение.
	// Переменные контейнеров dev имеют префикс DEV_ и сюда не попадают.
	EnvPrefix = "ALVEOLA_"
	// FileEnv — путь к необязательному файлу конфигурации в формате YAML
	// (в кластере — ConfigMap, смонтированный файлом).
	FileEnv = "ALVEOLA_CONFIG_FILE"
	// envLevelSep разделяет уровни ключа: ALVEOLA_HTTP__READ_HEADER_TIMEOUT
	// → http.read_header_timeout. Одинарное подчёркивание остаётся частью
	// имени ключа.
	envLevelSep = "__"
)

// Config — конфигурация процесса. Разделы добавляются задачами, которым
// они нужны (00-conventions.md, раздел 5, таблица разделов), — в эту
// структуру, в defaults(), в .env.example и в таблицу соглашений.
type Config struct {
	App     App     `koanf:"app"`
	HTTP    HTTP    `koanf:"http"`
	Log     Log     `koanf:"log"`
	OTel    OTel    `koanf:"otel"`
	PG      PG      `koanf:"pg"`
	Crypto  Crypto  `koanf:"crypto"`
	OIDC    OIDC    `koanf:"oidc"`
	MQTT    MQTT    `koanf:"mqtt"`
	CH      CH      `koanf:"ch"`
	SMTP    SMTP    `koanf:"smtp"`
	Redis   Redis   `koanf:"redis"`
	Session Session `koanf:"session"`
	// KeycloakAdmin — административный API управляемой области (R0.4.3).
	KeycloakAdmin KeycloakAdmin `koanf:"keycloak_admin"`
	// WebPush — канал Web Push (R0.8.6).
	WebPush WebPush `koanf:"webpush"`
	// RuStorePush — канал push приложения Android через RuStore Push
	// (R2.7.3).
	RuStorePush RuStorePush `koanf:"rustore_push"`
	// FCM — канал push приложения Android через Firebase Cloud Messaging
	// (R2.7.3).
	FCM FCM `koanf:"fcm"`
	// Bus — шина событий: внутрипроцессная (R0.2.9; размер пула
	// обработчиков — R0.10.3) или Kafka (R2.2.2).
	Bus Bus `koanf:"bus"`
	// Kafka — подключение шины к Kafka при bus.driver=kafka (R2.2.2).
	Kafka Kafka `koanf:"kafka"`
	// Provisioning — точка входа устройств device.<домен> (R1.1.2).
	Provisioning Provisioning `koanf:"provisioning"`
	// ObjectStore — S3-совместимое объектное хранилище (R1.2.1).
	ObjectStore ObjectStore `koanf:"objectstore"`
	// Firmware — обновление прошивки устройств по воздуху (R1.2.1).
	Firmware Firmware `koanf:"firmware"`
	// Permify — движок авторизации отдельным процессом (R1.3.1).
	Permify Permify `koanf:"permify"`
	// Authz — реализация порта авторизации (R1.3.3).
	Authz Authz `koanf:"authz"`
	// RateLimit — ограничение частоты клиентского API (R1.3.11).
	RateLimit RateLimit `koanf:"ratelimit"`
	// DataLifecycle — выгрузка и удаление данных организации (R1.5.2).
	DataLifecycle DataLifecycle `koanf:"datalifecycle"`
	// Status — сводка состояния платформы (R1.7.2).
	Status Status `koanf:"status"`
	// Flags — признаки функциональности по организации (flagd, R1.8.3).
	Flags Flags `koanf:"flags"`
	// OpenBao — хранилище ключей организаций (crypto.keystore = openbao,
	// R2.1.4).
	OpenBao OpenBao `koanf:"openbao"`
	// RabbitMQ — очередь уведомлений в брокере (решение Р-12, R2.4.1).
	RabbitMQ RabbitMQ `koanf:"rabbitmq"`
	// GRPC — внутренний транспорт между выделенными сервисами (R2.5.1).
	GRPC GRPC `koanf:"grpc"`
	// Services — адреса выделенных сервисов (R2.5.1).
	Services Services `koanf:"services"`
	// Leader — аренда Kubernetes Lease активной реплики планировщика
	// (R2.5.6).
	Leader Leader `koanf:"leader"`
}

// Leader — выбор активной реплики через Kubernetes Lease (R2.5.6, G1-77):
// очередь заданий планировщика работает только у держателя аренды.
// Держатель — app.instance_id (имя пода). Пустое имя аренды — без неё:
// лидера периодических заданий выбирает river, как в процессе serve.
type Leader struct {
	// Lease — имя объекта coordination.k8s.io/v1 Lease.
	Lease string `koanf:"lease" validate:"omitempty,hostname_rfc1123,max=63"`
	// Namespace — пространство имён аренды: то же, что у пода (права на
	// аренды — Role его пространства имён).
	Namespace string `koanf:"namespace" validate:"required_with=Lease,omitempty,hostname_rfc1123,max=63"`
}

// GRPC — внутренний транспорт Gateway → сервисы и сервис → сервис
// (13a-technology-stack.md, раздел 3.2; R2.5.1). Шифрование и проверку
// подлинности на этом пути несёт сервисная сетка: TLS в процессе нет.
type GRPC struct {
	// Addr — адрес слушателя gRPC. Пусто — процесс serve gRPC не
	// обслуживает (пока ни один модуль не выделен); выделенному сервису
	// обязателен.
	Addr string `koanf:"addr" validate:"omitempty,listen_addr"`
	// ShutdownTimeout — сколько при остановке ждать вызовов в полёте
	// (GracefulStop); затем соединения закрываются.
	ShutdownTimeout time.Duration `koanf:"shutdown_timeout" validate:"gt=0,lte=60s"`
	// CallTimeout — срок исходящего вызова, если у контекста своего срока
	// нет: зависший сервис не держит запрос Gateway бесконечно.
	CallTimeout time.Duration `koanf:"call_timeout" validate:"gt=0,lte=60s"`
}

// Services — адреса выделенных сервисов, host:port (R2.5.1). Пустой адрес
// значит, что модуль работает в процессе: так порт модуля остаётся
// реализованным прикладным сервисом, а не gRPC-клиентом
// (go-module-structure.md, раздел 6).
type Services struct {
	// Notifications — alveola.notifications.v1.NotificationsService;
	// вызывает монолит.
	Notifications string `koanf:"notifications" validate:"omitempty,hostname_port"`
	// Tenant — alveola.tenant.v1.TenantService: сервис tenant (R2.5.6),
	// в dev и тестах — процесс serve. Вызывают Gateway, планировщик и
	// выделенные сервисы. Процесс serve с этим значением не запускается
	// (модуль у него только в процессе); `alveola migrate service-access`
	// по нему отзывает у монолита права на схему tenants.
	Tenant string `koanf:"tenant" validate:"omitempty,hostname_port"`
	// Identity — alveola.identity.v1.IdentityService сервиса identity
	// (R2.5.6); вызывают Gateway и планировщик. У процесса serve — как
	// Tenant (схема profiles).
	Identity string `koanf:"identity" validate:"omitempty,hostname_port"`
	// Admin — alveola.admin.v1.PlatformAdminService сервиса admin
	// (R2.5.6): журнал операторов, журнал действий организации, сводка
	// состояния платформы, уничтожение ключей; вызывают Gateway и
	// планировщик. У процесса serve — как Tenant (схема audit).
	Admin string `koanf:"admin" validate:"omitempty,hostname_port"`
	// Devices — alveola.deviceidentity.v1.DeviceRegistryService и
	// DeviceProvisioningService сервиса devices (R2.5.5); вызывают
	// выделенные сервисы и процесс serve. Задан у процесса serve — модули
	// device/identity и device/provisioning не в процессе (нужен bus.driver
	// kafka); пусто — в процессе, как до R2.5.5.
	Devices string `koanf:"devices" validate:"omitempty,hostname_port"`
	// Monitoring — alveola.monitoringrules.v1.MonitoringRulesService:
	// сервис monitoring (R2.5.4). Вызывают сервис агрегации (R2.5.3), а в
	// процессе serve заданный адрес выключает модуль: правила, тревоги,
	// подписки и очередь напоминаний — у сервиса, Gateway, планировщик и
	// Tenant вызывают его.
	Monitoring string `koanf:"monitoring" validate:"omitempty,hostname_port"`
	// DeviceRuntime — alveola.deviceruntime.v1.DeviceRuntimeService: сервис
	// device-runtime (R2.5.4). В процессе serve заданный адрес выключает
	// модуль: признаки живости, обход индекса присутствия, команды и вебхук
	// присутствия брокера — у сервиса, Gateway и планировщик вызывают его.
	DeviceRuntime string `koanf:"device_runtime" validate:"omitempty,hostname_port"`
	// TelemetryAggregation —
	// alveola.aggregation.v1.TelemetryAggregationService; вызывают Gateway
	// и планировщик монолита (R2.5.3).
	TelemetryAggregation string `koanf:"telemetry_aggregation" validate:"omitempty,hostname_port"`
	// TelemetryIngestion — конвейер приёма работает выделенным сервисом
	// telemetry-ingestion (R2.5.3). Адреса нет: у конвейера нет входящего
	// контракта, он только читает шину. true — монолит не собирает
	// конвейер, приёмник ClickHouse и подписки модуля; авторизационный
	// hook брокера остаётся в монолите до R2.5.5.
	TelemetryIngestion bool `koanf:"telemetry_ingestion"`
	// Scheduler — планировщик работает выделенным сервисом scheduler
	// (R2.5.6). Адреса нет: входящего контракта у планировщика нет. Значение
	// читает только `alveola migrate service-access` (права на схему
	// scheduler), как services.tenant, services.identity и services.admin:
	// модули tenant, identity, admin и планировщик в процессе монолита
	// работают только целиком, и монолит с любым из этих значений не
	// запускается (cmd/alveola, serve).
	Scheduler bool `koanf:"scheduler"`
}

// RabbitMQ — очередь уведомлений notifications.critical и
// notifications.default в RabbitMQ (решение Р-12; 13a-technology-stack.md,
// раздел 4.2; R2.4.1). Пустой url — очередь river схемы notifications
// (R0.8.2): dev без брокера и окружения до R2.4.
type RabbitMQ struct {
	// URL — amqps://alveola-rabbitmq.notifications.svc:5671/alveola в
	// кластере (последний сегмент — виртуальный хост); amqp:// — только
	// dev. Учётных данных в адресе нет: адрес попадает в журналы.
	URL string `koanf:"url" validate:"omitempty,url"`
	// Username, Password — пользователь приложения виртуального хоста
	// (deploy/staging/rabbitmq-topology.yaml: только публикация и чтение
	// очередей уведомлений).
	Username string `koanf:"username"`
	Password Secret `koanf:"password"`
	// CAFile — CA сертификата брокера (PEM, файл из Secret); пусто —
	// системные корни.
	CAFile string `koanf:"ca_file"`
	// DeclareTopology — объявлять обменники и очереди при подключении:
	// dev и тесты. В кластере топологию объявляет Messaging Topology
	// Operator: у пользователя приложения нет прав configure.
	DeclareTopology bool `koanf:"declare_topology"`
	// CriticalWorkers, DefaultWorkers — обработчиков пулов
	// notifications.critical и notifications.default в процессе.
	CriticalWorkers int `koanf:"critical_workers" validate:"gte=1,lte=100"`
	DefaultWorkers  int `koanf:"default_workers" validate:"gte=1,lte=100"`
}

// Flags — служба признаков функциональности (13a-technology-stack.md,
// раздел 11.2; R1.8.3): flagd отдельным процессом, к которому приложение
// обращается клиентом OpenFeature по протоколу удалённой оценки OFREP.
// Признак вычисляется для организации (контекст оценки — tenantId), а не
// глобально: так включается вход через корпоративный SSO (FR-3,
// 11-cicd-and-environments.md, раздел 1).
type Flags struct {
	// OFREPURL — адрес OFREP flagd (порт 8016): http://alveola-flagd:8016
	// в кластере, http://localhost:8016 в dev. Пусто — служба не
	// подключена, и все признаки выключены: возможность, требующая
	// признака, недоступна, а не включена по умолчанию.
	OFREPURL string `koanf:"ofrep_url" validate:"omitempty,http_url"`
	// Timeout — предельное время одной оценки. Превышение — отказ службы
	// (503 там, где признак решает исход), а не «выключено» молча.
	Timeout time.Duration `koanf:"timeout" validate:"gt=0,lte=10s"`
}

// Status — сводка состояния платформы (FR-36, US-803; R1.7.2): приём
// оповещений Alertmanager на служебном слушателе и ссылка на панели
// показателей в ответе getPlatformStatus.
type Status struct {
	// WebhookToken — ключ, который Alertmanager передаёт в заголовке
	// Authorization: Bearer (http_config.authorization вебхука). Пусто —
	// вебхук не регистрируется: инциденты объявляет только дежурный
	// (alveola status incident open). Не короче 32 символов: ключом
	// меняется сводка, которую видят все клиенты.
	WebhookToken Secret `koanf:"webhook_token" validate:"omitempty,min=32"`
	// DashboardURL — ссылка на дашборд показателей (dashboardUrl ответа);
	// пусто — ссылки нет.
	DashboardURL string `koanf:"dashboard_url" validate:"omitempty,http_url"`
}

// DataLifecycle — выгрузка (FR-46, NFR-COMPL-1; R1.5.2) и удаление
// (FR-47, R1.5.3) данных организации: архивы — в объектном хранилище, ссылка клиенту — подписанная,
// с коротким сроком. Пустой Bucket — выгрузка не настроена: заявка
// принимается, а задание переводит её в FAILED с причиной.
type DataLifecycle struct {
	// Bucket — бакет архивов выгрузки (alveola-exports); требует
	// objectstore.endpoint. Без блокировки объектов (Object Lock): архив
	// удаляется по сроку и при удалении данных организации.
	Bucket string `koanf:"bucket"`
	// ExportTTL — сколько хранится архив выгрузки (168h): после срока
	// заявка — COMPLETED, архив удаляется.
	ExportTTL time.Duration `koanf:"export_ttl" validate:"gte=1h,lte=720h"`
	// LinkTTL — срок подписанной ссылки на архив, которую Gateway выдаёт
	// при каждом чтении заявки (15m): действующей ссылки нет ни в базе, ни
	// в её резервных копиях.
	LinkTTL time.Duration `koanf:"link_ttl" validate:"gte=1m,lte=24h"`
	// QuietPeriod — тишина после отвязки устройств удаляемой организации
	// перед удалением её показаний (2m, R1.5.3): показание, принятое до
	// отвязки, доходит до ClickHouse через шину за секунды, кэш
	// разрешения устройства живёт до минуты (R0.6.3).
	QuietPeriod time.Duration `koanf:"quiet_period" validate:"gte=1s,lte=1h"`
}

// App — сведения о процессе.
type App struct {
	// Env — окружение: от него зависят умолчания журналов и проверки
	// безопасности в следующих задачах.
	Env string `koanf:"env" validate:"required,oneof=dev staging prod"`
	// InstanceID — идентификатор экземпляра (в кластере — имя пода).
	// По умолчанию — имя хоста.
	InstanceID string `koanf:"instance_id" validate:"required"`
}

// HTTP — слушатели HTTP и их таймауты (13a-technology-stack.md, раздел 3.1).
type HTTP struct {
	// Addr — клиентский API и BFF (/api/v1).
	Addr string `koanf:"addr" validate:"required,listen_addr"`
	// SupportAddr — консоль поддержки (/support/**): отдельный слушатель
	// с первого релиза, отдельный периметр (T-71, 00-conventions.md,
	// раздел 14).
	SupportAddr string `koanf:"support_addr" validate:"required,listen_addr,nefield=Addr"`
	// OpsAddr — служебный слушатель: /healthz, /readyz, /metrics. Наружу
	// не публикуется.
	OpsAddr string `koanf:"ops_addr" validate:"required,listen_addr,nefield=Addr,nefield=SupportAddr"`
	// ReadHeaderTimeout обязателен: без него сервер уязвим к Slowloris, и
	// gosec (G112) блокирует слияние.
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout" validate:"gt=0"`
	// WriteTimeout — с учётом самого долгого легального запроса.
	WriteTimeout time.Duration `koanf:"write_timeout" validate:"gt=0"`
	// ShutdownTimeout — сколько ждать завершения запросов в полёте при
	// остановке. Меньше terminationGracePeriodSeconds пода (30 с).
	ShutdownTimeout time.Duration `koanf:"shutdown_timeout" validate:"gt=0"`
	// PublicBaseURL — внешний адрес клиентского API (ссылки в письмах,
	// адрес возврата OIDC).
	PublicBaseURL string `koanf:"public_base_url" validate:"required,url"`
	// TrustedProxies — сети собственных балансировщиков (CIDR). Заголовку
	// X-Forwarded-For доверяют только от них (13a-technology-stack.md,
	// раздел 3.1); пустой перечень — не доверять никому. В переменной
	// окружения — через запятую.
	TrustedProxies []string `koanf:"trusted_proxies" validate:"dive,cidr"`
	// WebDir — каталог сборки веб-клиента (apps/web/dist): клиентский
	// слушатель раздаёт SPA и PWA с того же источника, что API и BFF
	// (R0.10.5). Пусто — раздачи нет (dev: веб-клиент — Vite на 5173); в
	// образе — /web.
	WebDir string `koanf:"web_dir" validate:"omitempty,dir"`
}

// Log — журнал процесса (00-conventions.md, раздел 13).
type Log struct {
	Level string `koanf:"level" validate:"required,oneof=debug info warn error"`
	// Format — json в staging и prod (разбирается Loki), text в dev.
	Format string `koanf:"format" validate:"required,oneof=json text"`
}

// OTel — экспорт трассировки и журналов в OTel Collector
// (13a-technology-stack.md, раздел 7). Метрики не экспортируются, а
// отдаются Prometheus на служебном слушателе (/metrics).
type OTel struct {
	// Endpoint — адрес OTLP/gRPC приёмника Collector
	// (http://otel-collector:4317). Пусто — экспорт выключен: трассировка
	// не ведётся, журнал пишется только в stdout.
	Endpoint string `koanf:"endpoint" validate:"omitempty,url"`
	// ServiceName — атрибут service.name ресурса.
	ServiceName string `koanf:"service_name" validate:"required"`
	// SampleRatio — доля корневых трасс, отправляемых в Collector. 1.0:
	// решение о хранении принимает tail sampling в Collector, а
	// head-sampling в SDK потерял бы трассы с ошибками (13a, раздел 7,
	// правило 2). Меньше 1 — только при перегрузке Collector.
	SampleRatio float64 `koanf:"sample_ratio" validate:"gte=0,lte=1"`
}

// PG — PostgreSQL (13a-technology-stack.md, раздел 3.5).
type PG struct {
	// DSN — пользователь приложения alveola:
	// postgres://alveola:...@host:5432/alveola?sslmode=...
	DSN Secret `koanf:"dsn" validate:"required"`
	// MaxConns — размер пула соединений процесса.
	MaxConns int32 `koanf:"max_conns" validate:"gte=1,lte=1000"`
	// MigrateDSN — владелец схем alveola_owner, от которого выполняется
	// alveola migrate. Нужен только подкоманде migrate (в кластере —
	// задаче миграций до выката); процессу serve не выдаётся.
	MigrateDSN Secret `koanf:"migrate_dsn"`
}

// Crypto — ключи шифрования хранимых значений (platform/crypto).
type Crypto struct {
	// MasterKey — ключ платформы AES-256, 32 байта в base64 (R0.2.10):
	// шифрует полезную нагрузку platform.failed_messages (И-7). Нужен
	// процессу serve и проверяется при его сборке (crypto.FromConfig);
	// подкоманде migrate не выдаётся, поэтому здесь не обязателен.
	// Ключ dev — в .env.example; в кластере — из Secret Kubernetes.
	MasterKey Secret `koanf:"master_key" validate:"omitempty,aes256key"`
	// HMACKey — ключ имитовставки HMAC-SHA256, не короче 32 байт в base64
	// (R0.5.1): коды привязки устройств хранятся только в виде
	// имитовставки с этим ключом (FR-14b; 06-data-contracts.md, раздел
	// 4.1: claim_code_hmac). Без ключа копия базы не позволяет подобрать
	// код перебором. Нужен процессу serve (привязка) и подкоманде
	// alveola device import; проверяется при их сборке
	// (crypto.MACFromConfig). Смена ключа делает недействительными все
	// выпущенные коды — их перевыпуск (ResetClaimCode) обязателен.
	HMACKey Secret `koanf:"hmac_key" validate:"omitempty,hmac256key"`
	// KeyStore — хранилище обёрнутых ключей организаций (crypto.KeyStore):
	// postgres — таблица platform.tenant_keys (R0.8.1; dev и R0–R1);
	// openbao — OpenBao (раздел openbao, R2.1.4; G5-19): ключи вне
	// копируемой базы. Ключи, ещё лежащие в platform.tenant_keys, при
	// openbao читаются оттуда, пока alveola data migrate-keys их не
	// перенесёт.
	KeyStore string `koanf:"keystore" validate:"required,oneof=postgres openbao"`
}

// OpenBao — хранилище секретов (13a-technology-stack.md, раздел 11.4;
// R2.1.4). Приложение обращается к нему само только за ключами
// организаций (crypto.keystore = openbao); остальные секреты доставляет
// в Secret Kubernetes External Secrets Operator.
type OpenBao struct {
	// Addr — адрес HTTP API: http://openbao.platform-services.svc:8200.
	// Открытый HTTP внутри кластера — под mTLS сервисной сетки
	// (PeerAuthentication STRICT в platform-services).
	Addr string `koanf:"addr" validate:"omitempty,http_url"`
	// Role — роль метода входа kubernetes: процесс входит токеном своей
	// учётной записи (JWTPath) и получает токен OpenBao с политикой роли.
	Role string `koanf:"role"`
	// AuthMount — путь метода входа kubernetes.
	AuthMount string `koanf:"auth_mount" validate:"required"`
	// JWTPath — файл токена учётной записи пода (Kubernetes обновляет его
	// сам; читается при каждом входе).
	JWTPath string `koanf:"jwt_path" validate:"required"`
	// Token — готовый токен OpenBao вместо входа по учётной записи: dev и
	// тесты (сервер -dev). При заданном token role не используется.
	Token Secret `koanf:"token"`
	// KeysMount — хранилище kv версии 2 ключей организаций.
	KeysMount string `koanf:"keys_mount" validate:"required"`
	// Timeout — предельное время одного обращения.
	Timeout time.Duration `koanf:"timeout" validate:"gt=0,lte=30s"`
}

// OIDC — области Keycloak, токены которых принимает платформа
// (13a-technology-stack.md, раздел 6.1; platform/authn, R0.2.13):
// управляемая область пользователей организаций и отдельная область
// alveola-platform сотрудников платформы. Вход веб-клиента через BFF
// (R0.4.2) — конфиденциальный клиент области клиентов: client_secret и
// redirect_url; вход в консоль поддержки через BFF (R1.4.1) —
// конфиденциальный клиент области сотрудников: platform_client_secret и
// platform_redirect_url.
type OIDC struct {
	// IssuerURL — издатель области клиентов:
	// http://localhost:8180/realms/alveola. Пусто — токены области не
	// принимаются.
	IssuerURL string `koanf:"issuer_url" validate:"omitempty,url"`
	// ClientID — адресат (aud) токенов области клиентов.
	ClientID string `koanf:"client_id" validate:"required_with=IssuerURL"`
	// PlatformIssuerURL — издатель области alveola-platform.
	PlatformIssuerURL string `koanf:"platform_issuer_url" validate:"omitempty,url,nefield=IssuerURL"`
	// PlatformClientID — адресат токенов области сотрудников.
	PlatformClientID string `koanf:"platform_client_id" validate:"required_with=PlatformIssuerURL"`
	// ClientSecret — секрет клиента client_id для обмена кода авторизации
	// и обновления токенов BFF (R0.4.2). Совпадает с KC_BFF_CLIENT_SECRET
	// области (deploy/keycloak).
	ClientSecret Secret `koanf:"client_secret" validate:"required_with=RedirectURL"`
	// RedirectURL — адрес возврата после входа: внешний адрес
	// /api/v1/auth/callback (в dev — через прокси Vite,
	// http://localhost:5173/api/v1/auth/callback). Зарегистрирован в
	// клиенте области. Пусто — вход через BFF выключен: остаётся только
	// токен в заголовке (bearerAuth).
	RedirectURL string `koanf:"redirect_url" validate:"required_with=ClientSecret,omitempty,url"`
	// PlatformClientSecret — секрет клиента platform_client_id
	// (alveola-support) для входа в консоль поддержки через BFF на её
	// слушателе (R1.4.1). Совпадает с KC_SUPPORT_CLIENT_SECRET области
	// alveola-platform.
	PlatformClientSecret Secret `koanf:"platform_client_secret" validate:"required_with=PlatformRedirectURL"`
	// PlatformRedirectURL — адрес возврата после входа в консоль:
	// /api/v1/auth/callback слушателя консоли (http.support_addr), каким
	// его видит браузер сотрудника, — в dev и в кластере через
	// kubectl port-forward http://localhost:8001/api/v1/auth/callback.
	// Зарегистрирован в клиенте alveola-support (KC_SUPPORT_ORIGIN). Пусто
	// — вход в консоль через BFF выключен: остаётся токен сотрудника в
	// заголовке.
	PlatformRedirectURL string `koanf:"platform_redirect_url" validate:"required_with=PlatformClientSecret,omitempty,url"`
}

// KeycloakAdmin — административный API управляемой области Keycloak
// (C4 L4 10g/04-idp-admin-client.puml): привязка учётной записи к
// организации и письмо подтверждения адреса при регистрации (R0.4.3),
// восстановление доступа (R0.4.5). Сервисная учётная запись — клиент
// alveola-admin с ролями manage-users и view-users (deploy/keycloak).
type KeycloakAdmin struct {
	// BaseURL — адрес Keycloak без /realms (http://localhost:8180; в
	// кластере — внутренний http://keycloak:8080).
	BaseURL string `koanf:"base_url" validate:"required,url"`
	// Realm — управляемая область пользователей организаций.
	Realm    string `koanf:"realm" validate:"required"`
	ClientID string `koanf:"client_id" validate:"required"`
	// ClientSecret — секрет клиента; совпадает с KC_ADMIN_CLIENT_SECRET
	// области. Обязателен процессу serve (проверяется при сборке).
	ClientSecret Secret `koanf:"client_secret"`
}

// WebPush — сервер приложения Web Push (RFC 8030) с аутентификацией VAPID
// (RFC 8292; C4 L4 10d/10-push-adapters.puml; FR-27a, US-903). Все три
// ключа пусты — канал push выключен (добавить push-подписку нельзя);
// заданы — только вместе (crossRules). Пара ключей — P-256: публичный —
// несжатая точка (65 байт), закрытый — скаляр (32 байта), оба в base64url
// без дополнения (порождает alveola webpush keys).
type WebPush struct {
	// VAPIDPublicKey — публичный ключ сервера приложения: его получает
	// браузер при подписке (applicationServerKey), отдаёт getPushConfig.
	VAPIDPublicKey string `koanf:"vapid_public_key"`
	// VAPIDPrivateKey — закрытый ключ: подпись JWT VAPID каждого запроса
	// к службе push браузера.
	VAPIDPrivateKey Secret `koanf:"vapid_private_key"`
	// Subject — контакт оператора сервера приложения для службы push
	// (утверждение sub JWT VAPID): mailto: или https:.
	Subject string `koanf:"subject"`
}

// RuStorePush — отправка push приложению Android через RuStore Push
// (R2.7.3; FR-27a, US-606; C4 L4 10d/10-push-adapters.puml): провайдер
// в юрисдикции РФ, приоритет 0 (08-threat-model…, раздел 5.7). API —
// POST {base_url}/v1/projects/{project_id}/messages:send с сервисным
// токеном проекта в заголовке Authorization
// (https://www.rustore.ru/help/sdk/push-notifications/send-push-notifications).
// project_id и service_token задаются вместе; оба пусты — провайдер
// выключен: токен RuStore добавить нельзя.
type RuStorePush struct {
	// ProjectID — идентификатор проекта push в консоли RuStore
	// («Push-уведомления → Проекты»); тот же идентификатор знает
	// приложение (app.config.ts, ALVEOLA_RUSTORE_PROJECT_ID).
	ProjectID string `koanf:"project_id"`
	// ServiceToken — сервисный токен проекта.
	ServiceToken Secret `koanf:"service_token"`
	// BaseURL — адрес API (https://vkpns.rustore.ru); в тестах — поддельный
	// сервер.
	BaseURL string `koanf:"base_url" validate:"required,url"`
}

// FCM — отправка push приложению Android через Firebase Cloud Messaging
// HTTP v1 (R2.7.3; FR-27a): резервный провайдер для устройств без
// RuStore, трансграничная передача (08-threat-model…, раздел 5.7). API —
// POST {base_url}/v1/projects/{project_id}/messages:send с токеном OAuth
// 2.0 сервисного аккаунта Firebase (область firebase.messaging; JWT
// RS256, RFC 7523), https://firebase.google.com/docs/cloud-messaging/send/v1-api.
// Пусто — провайдер выключен.
type FCM struct {
	// ServiceAccount — ключ сервисного аккаунта Firebase: JSON целиком
	// (project_id, client_email, private_key, private_key_id, token_uri),
	// как его выдаёт консоль Google Cloud. Проверяется при запуске serve.
	ServiceAccount Secret `koanf:"service_account"`
	// BaseURL — адрес API (https://fcm.googleapis.com); в тестах —
	// поддельный сервер. Адрес выдачи токена OAuth — token_uri ключа.
	BaseURL string `koanf:"base_url" validate:"required,url"`
}

// Bus — шина событий (msgbus): внутрипроцессная R0–R1 (outbox и очередь
// river, R0.2.9) либо Kafka (R2.2.2). Модули объявлений не меняют —
// реализацию порта выбирает сборка приложения.
type Bus struct {
	// Driver — реализация шины: inproc (по умолчанию: dev, тесты модулей,
	// R0–R1) или kafka (R2: staging и prod; раздел kafka).
	Driver string `koanf:"driver" validate:"oneof=inproc kafka"`
	// MaxWorkers — одновременно выполняемых доставок событий подписчикам
	// в процессе. Каждое показание доставляется по меньшей мере двум
	// подписчикам (запись в ClickHouse и оценка правил), и доставка держит
	// обработчик на время своей транзакции: при прежних 10 обработчиках
	// профиль NFR-PERF-4 (150 показаний/с в пике) копил очередь, и P95
	// «приём → тревога» вырастал до 29 с (нагрузочное испытание R0.10.3);
	// при 50 — меньше секунды. Обработчик ждёт соединения из пула
	// pg.max_conns, а не держит своё: пул соединений не увеличивается.
	MaxWorkers int `koanf:"max_workers" validate:"gte=1,lte=500"`
}

// Kafka — подключение шины к кластеру Kafka (R2.2.1, R2.2.2). Принципалы
// Kafka — ограниченные контексты (deploy/staging/kafka-users.yaml):
// публикатор каждой исходящей таблицы и каждая подписка подключаются своим
// принципалом SCRAM-SHA-512, пароль которого — файл с именем принципала в
// каталоге CredentialsDir.
type Kafka struct {
	// Brokers — начальные адреса брокеров host:port
	// (alveola-kafka-bootstrap.telemetry.svc:9093 в кластере).
	Brokers []string `koanf:"brokers" validate:"dive,hostname_port"`
	// CAFile — сертификаты кластерного центра Strimzi в PEM: TLS к
	// брокерам. Файл перечитывается при смене — продление центра (новый
	// сертификат рядом со старым) не требует перезапуска. Пусто — без TLS
	// (только dev и тесты).
	CAFile string `koanf:"ca_file"`
	// CredentialsDir — каталог паролей принципалов (Secret alveola-kafka,
	// смонтированный каталогом): файл <принципал> с паролем, читается при
	// каждой аутентификации. Пусто — без SASL (только dev и тесты).
	CredentialsDir string `koanf:"credentials_dir"`
	// AutoCreateTopics — создавать недостающие топики (только dev: брокер
	// compose). В кластере топики — ресурсы KafkaTopic (R2.2.1).
	AutoCreateTopics bool `koanf:"auto_create_topics"`
	// SchemaRegistryURL — реестр схем Apicurio Registry (R2.2.3;
	// http://schema-registry.telemetry.svc:8080 в кластере): тело
	// события в Kafka — Avro с заголовком schema_id; задача миграций
	// регистрирует по нему схемы (alveola migrate schemas). Пусто — тело
	// JSON без schema_id (только dev и тесты).
	SchemaRegistryURL string `koanf:"schema_registry_url" validate:"omitempty,http_url"`
}

// RateLimit — ограничение частоты клиентского API Gateway (R1.3.11;
// 05-api-contracts-overview.md, раздел 2.11; 10a/08): пределы
// организации по тарифу, анонимных путей по адресу и подсети и суточные
// пределы дорогих операций. Сами пределы — таблица тарифов
// (internal/gateway/app/ratelimit), а не настройка: они часть тарифа.
type RateLimit struct {
	// Enabled — false выключает прослойку целиком (аварийный выключатель;
	// пределы восстановления доступа и привязки устройства действуют
	// независимо от неё).
	Enabled bool `koanf:"enabled"`
	// Replicas — ожидаемое число реплик Gateway: при отказе Redis каждая
	// реплика переходит на процессный счётчик с пределом, делённым на
	// это число и округлённым вверх (10a/08, storeFailureRule).
	Replicas int `koanf:"replicas" validate:"gte=1,lte=100"`
}

// Redis — хранилище серверных сессий BFF и ключей идемпотентности
// (13a-technology-stack.md, раздел 11.5). Один узел (addr) — dev и R0–R1;
// с R2.1.4 в кластере — Sentinel: главная реплика и две ведомые,
// переключение главной — Sentinel.
type Redis struct {
	// Addr — host:port одного узла; при заданном master_name не
	// используется.
	Addr string `koanf:"addr" validate:"required,hostname_port"`
	// Password — пароль узлов Redis и узлов Sentinel (у обоих один:
	// Secret redis, deploy/staging/redis.yaml).
	Password Secret `koanf:"password"`
	// DB — номер логической базы.
	DB int `koanf:"db" validate:"gte=0,lte=15"`
	// MasterName — имя главной реплики в Sentinel (R2.1.4). Задано —
	// адрес главной клиент спрашивает у узлов sentinel_addrs и после
	// переключения переподключается к новой главной сам.
	MasterName string `koanf:"master_name" validate:"required_with=SentinelAddrs"`
	// SentinelAddrs — узлы Sentinel, host:port через запятую; нужен
	// хотя бы один отвечающий.
	SentinelAddrs []string `koanf:"sentinel_addrs" validate:"required_with=MasterName,dive,hostname_port"`
}

// Session — серверная сессия веб-клиента (схема bffSession контракта;
// 10a/03-bff-session-manager.puml).
type Session struct {
	// CookieName — кука идентификатора сессии: __Host-sid (контракт).
	// Префикс __Host- требует Secure и запрещает атрибут Domain: кука не
	// принимается с поддомена.
	CookieName string `koanf:"cookie_name" validate:"required"`
	// TTL — предельный срок сессии от входа: по его истечении нужен новый
	// вход, даже если пользователь активен. Не больше
	// ssoSessionMaxLifespan области (10 ч).
	TTL time.Duration `koanf:"ttl" validate:"gt=0,lte=10h"`
	// Secure — атрибут Secure кук сессии и CSRF. false допустим только в
	// dev (crossRules) и только вместе с именами без префикса __Host-:
	// браузер отбрасывает куку __Host- без Secure. http://localhost
	// браузеры считают безопасным источником, поэтому в dev через
	// http://localhost:5173 достаточно значения по умолчанию.
	Secure bool `koanf:"secure"`
}

// MQTT — брокер EMQX (13a-technology-stack.md, раздел 4.3). Подписчик
// конвейера приёма подключается к слушателю сервисов брокера
// (deploy/emqx/emqx.conf, порт 1884, R0.3.4). Токенов устройств (R0.3.3)
// нет с R1.1.4: устройства аутентифицируются сертификатом, и ключи
// mqtt.device_token_secret, mqtt.device_token_ttl отвергаются как
// неизвестные.
type MQTT struct {
	// BrokerURL — слушатель сервисов: mqtt://emqx:1884 (tls:// — с TLS).
	BrokerURL string `koanf:"broker_url" validate:"required,url"`
	// ClientID — идентификатор клиента MQTT подписчика. Пусто —
	// «alveola-ingestion-<app.instance_id>»: у каждой реплики свой
	// идентификатор (брокер разрывает прежнее подключение с тем же
	// идентификатором), а общая подписка делит сообщения между ними.
	ClientID string `koanf:"client_id"`
	// Username, Password — учётная запись сервиса во встроенной базе
	// брокера (deploy/emqx/auth-bootstrap.csv в dev).
	Username string `koanf:"username" validate:"required"`
	Password Secret `koanf:"password"`
}

// Provisioning — точка входа устройств device.<домен> (решение Р-9;
// R1.1.2): отдельный слушатель HTTPS с взаимной аутентификацией по
// сертификату. Пустой addr — точка входа выключена (dev без PKI, служебные
// подкоманды). Пути к файлам при загрузке не проверяются: задача миграций
// в кластере получает тот же config, но файлов PKI не монтирует, — их
// читает serve при запуске (отказ запуска, если файла нет).
type Provisioning struct {
	// Addr — слушатель mTLS (:8443).
	Addr string `koanf:"addr" validate:"omitempty,listen_addr"`
	// CertFile, KeyFile — сертификат сервера device.<домен> с цепочкой до
	// центра серверов и его ключ (cert-manager; dev — make dev-pki).
	CertFile string `koanf:"cert_file" validate:"required_with=Addr"`
	KeyFile  string `koanf:"key_file" validate:"required_with=Addr"`
	// FactoryCAFile — заводская иерархия (factory-ca.pem): основание
	// первичного выпуска. DeviceCAFile — иерархия устройств (device-ca.pem,
	// тот же набор, что у брокера): основание ротации (R1.1.6).
	FactoryCAFile string `koanf:"factory_ca_file" validate:"required_with=Addr"`
	DeviceCAFile  string `koanf:"device_ca_file" validate:"required_with=Addr"`
	// ProxyProtocol — соединения приходят с заголовком PROXY от
	// балансировщика из сетей http.trusted_proxies (Traefik с пропуском
	// TLS): без него адрес клиента — адрес пода балансировщика.
	ProxyProtocol bool `koanf:"proxy_protocol"`
	// CAURL — API удостоверяющего центра устройств step-ca (R1.1.3):
	// https://step-ca:9000. Имя адреса — в dnsNames центра.
	CAURL string `koanf:"ca_url" validate:"required_with=Addr,omitempty,url"`
	// CARootFile — корень устройств: им проверяется сертификат TLS центра.
	CARootFile string `koanf:"ca_root_file" validate:"required_with=Addr"`
	// CAProvisioner — имя провизионера JWK (deploy/step-ca/ca.json).
	CAProvisioner string `koanf:"ca_provisioner" validate:"required"`
	// CAProvisionerKeyFile — закрытый ключ провизионера, JWK в JSON
	// (deploy/pki/pki.sh provisioner): файл из Secret step-ca-provisioner,
	// как сертификат сервера, — в dev его порождает make dev-pki.
	CAProvisionerKeyFile string `koanf:"ca_provisioner_key_file" validate:"required_with=Addr"`
	// CertificateTTL — срок операционного сертификата: не больше 90 суток
	// (FR-17c; claims провизионера — тот же предел).
	CertificateTTL time.Duration `koanf:"certificate_ttl" validate:"gt=0,lte=2160h"`
	// MQTTURL — слушатель устройств брокера, который получает устройство в
	// ответе bootstrap (mqttEndpoint): mqtts://mqtt.alveola.ru:8883.
	MQTTURL string `koanf:"mqtt_url" validate:"required_with=Addr,omitempty,url"`
	// BrokerAPIURL — HTTP API брокера EMQX (http://emqx:18083): отзыв
	// сертификата запрещает идентификатор клиента и разрывает сессию
	// устройства (R1.1.5, FR-17a). BrokerAPIKey, BrokerAPISecret — ключ API
	// из bootstrap-файла брокера (deploy/emqx/api-keys.bootstrap в dev).
	BrokerAPIURL    string `koanf:"broker_api_url" validate:"required_with=Addr,omitempty,url"`
	BrokerAPIKey    string `koanf:"broker_api_key" validate:"required_with=Addr"`
	BrokerAPISecret Secret `koanf:"broker_api_secret" validate:"required_with=Addr"`
	// RevocationBanTTL — срок запрета идентификатора клиента при отзыве:
	// больше времени, за которое новый список отзыва доходит до брокера
	// (обновление кэша EMQX — не чаще раза в минуту, получение списка
	// приложением — 10 с), — не меньше 90 с (R1.1.5, NFR-SEC-5).
	RevocationBanTTL time.Duration `koanf:"revocation_ban_ttl" validate:"gte=90s"`
	// RotationOverlap — окно перекрытия ротации (R1.1.6; 10f/03):
	// столько прежний сертификат действует после выпуска нового, если
	// устройство не подтвердило новый публикацией раньше. Не меньше часа
	// (период задания) и не больше 14 суток (окно ротации).
	RotationOverlap time.Duration `koanf:"rotation_overlap" validate:"gte=1h,lte=336h"`
}

// ObjectStore — S3-совместимое объектное хранилище (C4 L2 09b,
// object_storage: подписанные образы прошивок, далее — архивы выгрузок):
// Selectel в staging и prod, RustFS в dev и тестах (R1.2.1). Пустой
// Endpoint — хранилище не настроено, и функции, которым оно нужно
// (обновление по воздуху), выключены.
type ObjectStore struct {
	// Endpoint — host:port API S3 (s3.ru-1.storage.selcloud.ru:443; dev —
	// localhost:9100).
	Endpoint string `koanf:"endpoint" validate:"omitempty,hostname_port"`
	// Region — регион бакетов (ru-1); пусто — определяется запросом
	// расположения бакета.
	Region string `koanf:"region"`
	// AccessKey, SecretKey — ключ сервисного пользователя хранилища.
	AccessKey string `koanf:"access_key" validate:"required_with=Endpoint"`
	SecretKey Secret `koanf:"secret_key" validate:"required_with=Endpoint"`
	// TLS — HTTPS к хранилищу; false допустимо только в dev (crossRules).
	TLS bool `koanf:"tls"`
}

// Firmware — обновление прошивки по воздуху (FR-19b, US-307; R1.2.1).
// Пустой Bucket — сервер OTA выключен: проверка обновления устройством
// отвечает «обновлений нет».
type Firmware struct {
	// Bucket — бакет подписанных образов (alveola-firmware); требует
	// objectstore.endpoint.
	Bucket string `koanf:"bucket"`
	// SigningKeysFile — открытые ключи подписи выпусков Secure Boot v2 в
	// PEM (sb-pub-0.pem и sb-pub-1.pem подряд; R1.0.3, раздел 4.5.1): ими
	// alveola firmware publish проверяет образ. Процессу serve не нужен.
	SigningKeysFile string `koanf:"signing_keys_file"`
	// MaxAttempts — сколько раз устройству предлагается образ после
	// неудачной загрузки; исчерпанные попытки — отказ, учитываемый в
	// пороге остановки выката.
	MaxAttempts int `koanf:"max_attempts" validate:"gte=1,lte=10"`
}

// Permify — движок авторизации (13a-technology-stack.md, раздел 6.2;
// authorization-model.md; R1.3.1): отдельный процесс со своим хранилищем,
// к которому приложение обращается по HTTP API. Схему отношений в него
// записывает alveola migrate permify, отношения — публикаторы outbox
// (R1.3.2), решения запрашивает адаптер порта platform/authz (R1.3.3).
type Permify struct {
	// URL — HTTP API Permify: http://permify:3476 в кластере.
	URL string `koanf:"url" validate:"required,http_url"`
	// Token — заранее выданный ключ (authn.preshared.keys Permify),
	// заголовок Authorization: Bearer. Пусто — без аутентификации
	// (Permify без authn; только тесты).
	Token Secret `koanf:"token"`
	// Tenant — арендатор Permify, в котором живут схема и отношения: t1 —
	// арендатор, который Permify создаёт сам. Организации Alveola
	// арендаторами Permify не являются: изоляция организаций выражена
	// отношением organization у площадок и устройств (schema.perm).
	Tenant string `koanf:"tenant" validate:"required,max=64"`
	// Timeout — предельное время одного обращения. Превышение — отказ
	// движка (503, R1.3.3), а не «нет доступа».
	Timeout time.Duration `koanf:"timeout" validate:"gt=0,lte=30s"`
}

// Authz — реализация порта platform/authz (R1.3.3; риск R-13: порт с
// двумя реализациями). Переключатель — реализация, а не «режим проверки»:
// настройки, ослабляющей проверку (разрешать при отказе), нет и не будет
// (10a/06-scope-resolver.puml, noFailOpenRule).
type Authz struct {
	// Engine — embedded: схема отношений вычисляется в процессе по
	// таблицам модулей (R0); permify: проверки — в движке Permify
	// (раздел permify), положительные решения кэшируются в Redis на 25 с.
	Engine string `koanf:"engine" validate:"required,oneof=embedded permify"`
}

// CH — ClickHouse, хранилище телеметрии (13a-technology-stack.md, раздел
// 2.2; 06-data-contracts.md, раздел 4.4). На R0–R1 — один узел (13a,
// раздел 13).
type CH struct {
	// Addr — нативный протокол, host:port (9000).
	Addr string `koanf:"addr" validate:"required,hostname_port"`
	// Database — база таблиц телеметрии (06, раздел 4.4: telemetry).
	// Миграции создают её, если её нет.
	Database string `koanf:"database" validate:"required,ch_identifier"`
	User     string `koanf:"user" validate:"required"`
	Password Secret `koanf:"password"`
}

// SMTP — почтовый релей канала email (C4 L4 10d/08-email-adapter.puml:
// собственный релей в контуре РФ, адрес получателя не покидает периметр).
// В dev и тестах — Mailpit (00-conventions.md, раздел 3.3).
type SMTP struct {
	// Addr — релей, host:port (587 — STARTTLS, 465 — TLS, 1025 — Mailpit).
	Addr string `koanf:"addr" validate:"required,hostname_port"`
	// From — адрес отправителя (заголовок From и конверт MAIL FROM).
	From string `koanf:"from" validate:"required,email"`
	// Username, Password — учётная запись релея (AUTH PLAIN). Пустое имя —
	// без аутентификации (Mailpit, релей с доступом по сети).
	Username string `koanf:"username"`
	Password Secret `koanf:"password"`
	// TLS — защита соединения: none — без шифрования (только dev и
	// staging с Mailpit; в prod запрещено, см. Validate), starttls —
	// STARTTLS после приветствия, tls — TLS с первого байта.
	TLS string `koanf:"tls" validate:"required,oneof=none starttls tls"`
	// Адреса получателей оповещений в конфигурации нет: с R0.8.3 их
	// отбирает модуль Notifications по участникам организации (10d/02);
	// прежний ключ alert_recipient скелета (R0.3.6) удалён и при загрузке
	// отвергается как неизвестный.
}

// SlogLevel возвращает уровень журнала для log/slog. Значение уже
// проверено валидатором.
func (l Log) SlogLevel() slog.Level {
	switch l.Level {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// defaults — значения по умолчанию, первый из трёх источников. Годятся
// для dev; в кластере перекрываются ConfigMap и Secret.
func defaults() map[string]any {
	// Имя хоста в поде Kubernetes совпадает с именем пода. Ошибка не
	// фатальна здесь: пустое значение отвергнет валидатор, и сообщение
	// укажет на app.instance_id.
	host, _ := os.Hostname() //nolint:errcheck // пустое имя отвергнет валидатор
	return map[string]any{
		"app.env":                  "dev",
		"app.instance_id":          host,
		"http.addr":                ":8000",
		"http.support_addr":        ":8001",
		"http.ops_addr":            ":9090",
		"http.read_header_timeout": "5s",
		"http.write_timeout":       "30s",
		"http.shutdown_timeout":    "20s",
		"http.public_base_url":     "http://localhost:8000",
		"grpc.shutdown_timeout":    "20s",
		"grpc.call_timeout":        "5s",
		"log.level":                "info",
		"log.format":               "json",
		"otel.endpoint":            "",
		"otel.service_name":        "alveola",
		"otel.sample_ratio":        1.0,
		"pg.max_conns":             10,
		"bus.max_workers":          50,
		"bus.driver":               "inproc",
		"ratelimit.enabled":        true,
		"ratelimit.replicas":       2,
		"mqtt.broker_url":          "mqtt://localhost:1884",
		"mqtt.username":            "alveola-ingestion",
		"ch.addr":                  "localhost:9000",
		"ch.database":              "telemetry",
		"ch.user":                  "alveola",
		"smtp.addr":                "localhost:1025",
		"smtp.from":                "noreply@alveola.local",
		"smtp.tls":                 "none",
		"rustore_push.base_url":    "https://vkpns.rustore.ru",
		"fcm.base_url":             "https://fcm.googleapis.com",
		"redis.addr":               "localhost:6379",
		"redis.db":                 0,
		"session.cookie_name":      "__Host-sid",
		"session.ttl":              "8h",
		"session.secure":           true,
		"keycloak_admin.base_url":  "http://localhost:8180",
		"keycloak_admin.realm":     "alveola",
		"keycloak_admin.client_id": "alveola-admin",
		// Точка входа устройств (R1.1.3): провизионер deploy/step-ca/ca.json,
		// срок сертификата — верхняя граница FR-17c.
		"provisioning.ca_provisioner":  "alveola-provisioning",
		"provisioning.certificate_ttl": "2160h",
		// Запрет идентификатора клиента при отзыве (R1.1.5): с запасом к
		// нижней границе 90 с.
		"provisioning.revocation_ban_ttl": "5m",
		// Окно перекрытия ротации (R1.1.6): трое суток.
		"provisioning.rotation_overlap": "72h",
		// Объектное хранилище и обновление по воздуху (R1.2.1).
		"objectstore.tls":       true,
		"firmware.max_attempts": 3,
		// Движок авторизации (R1.3.1): HTTP API Permify из deploy/compose,
		// арендатор по умолчанию.
		"permify.url":     "http://localhost:3476",
		"permify.tenant":  "t1",
		"permify.timeout": "2s",
		// Реализация порта авторизации (R1.3.3): встроенная, пока
		// отношения не перенесены в движок сверкой (R1.3.4).
		"authz.engine": "embedded",
		// Выгрузка данных организации (R1.5.2): архив — неделю, ссылка —
		// 15 минут.
		"datalifecycle.export_ttl": "168h",
		"datalifecycle.link_ttl":   "15m",
		// Удаление данных организации (R1.5.3): тишина приёма показаний
		// после отвязки устройств.
		"datalifecycle.quiet_period": "2m",
		// Оценка признака функциональности (R1.8.3): flagd отвечает за
		// миллисекунды, 2 с — с запасом на перезапуск пода.
		"flags.timeout": "2s",
		// Ключи организаций (R0.8.1) — в базе, пока окружение не
		// переключено на OpenBao (R2.1.4).
		"crypto.keystore":    "postgres",
		"openbao.auth_mount": "kubernetes",
		"openbao.jwt_path":   "/var/run/secrets/kubernetes.io/serviceaccount/token",
		"openbao.keys_mount": "alveola-keys",
		"openbao.timeout":    "5s",
		// Очередь уведомлений в RabbitMQ (R2.4.1): выделенный пул
		// критической очереди меньше, но не делится ни с кем.
		"rabbitmq.critical_workers": 5,
		"rabbitmq.default_workers":  10,
	}
}

// Load читает конфигурацию из трёх источников по порядку (каждый
// следующий перекрывает предыдущий): значения по умолчанию → файл
// ALVEOLA_CONFIG_FILE → переменные ALVEOLA_*. Невалидная конфигурация —
// ошибка: процесс не должен подниматься и падать позже, на первом
// обращении к неверно заданному адресу.
func Load() (Config, error) {
	return load(os.Environ)
}

// LoadWithout — Load для процесса, которому разделы sections не нужны
// (R2.5.3: сервису агрегации — PostgreSQL): нарушения правил этих разделов
// не мешают запуску, остальные проверяются как обычно.
func LoadWithout(sections ...string) (Config, error) {
	return loadWithout(os.Environ, sections...)
}

func loadWithout(environ func() []string, sections ...string) (Config, error) {
	cfg, err := load(environ)
	var invalid *ValidationError
	if !errors.As(err, &invalid) {
		return cfg, err
	}
	var rest []string
	for _, p := range invalid.Problems {
		if !slices.ContainsFunc(sections, func(s string) bool { return strings.HasPrefix(p, s+".") }) {
			rest = append(rest, p)
		}
	}
	if len(rest) > 0 {
		return Config{}, &ValidationError{Problems: rest}
	}
	return decode(environ)
}

// load — Load с подменяемым источником переменных окружения: тесты
// передают свой список и выполняются параллельно, не трогая окружение
// процесса.
func load(environ func() []string) (Config, error) {
	cfg, err := decode(environ)
	if err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// decode — значения трёх источников без проверки правил.
func decode(environ func() []string) (Config, error) {
	k := koanf.New(".")

	if err := k.Load(confmap.Provider(defaults(), "."), nil); err != nil {
		return Config{}, fmt.Errorf("значения по умолчанию: %w", err)
	}

	if path := lookupEnv(environ, FileEnv); path != "" {
		if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
			return Config{}, fmt.Errorf("файл конфигурации %s: %w", path, err)
		}
	}

	if err := k.Load(env.Provider(".", env.Opt{
		Prefix:        EnvPrefix,
		TransformFunc: envKey,
		EnvironFunc:   environ,
	}), nil); err != nil {
		return Config{}, fmt.Errorf("переменные окружения: %w", err)
	}

	var cfg Config
	if err := k.UnmarshalWithConf("", &cfg, koanf.UnmarshalConf{
		DecoderConfig: &mapstructure.DecoderConfig{
			DecodeHook: mapstructure.ComposeDecodeHookFunc(
				mapstructure.StringToTimeDurationHookFunc(),
				mapstructure.StringToSliceHookFunc(","),
			),
			// Строки из окружения приводятся к числам и логическим
			// значениям.
			WeaklyTypedInput: true,
			// Неизвестный ключ — ошибка, а не молчаливый пропуск: опечатка
			// в ALVEOLA_HTTP__ADR иначе оставила бы значение по умолчанию.
			ErrorUnused: true,
		},
	}); err != nil {
		return Config{}, fmt.Errorf("разбор конфигурации: %w", err)
	}
	return cfg, nil
}

// envKey превращает имя переменной в ключ конфигурации:
// ALVEOLA_HTTP__READ_HEADER_TIMEOUT → http.read_header_timeout.
// Пустой ключ koanf пропускает.
func envKey(name, value string) (string, any) {
	if name == FileEnv {
		// Путь к файлу — параметр загрузки, а не ключ конфигурации.
		return "", nil
	}
	key := strings.TrimPrefix(name, EnvPrefix)
	key = strings.ToLower(strings.ReplaceAll(key, envLevelSep, "."))
	return key, value
}

func lookupEnv(environ func() []string, name string) string {
	prefix := name + "="
	for _, kv := range environ() {
		if v, ok := strings.CutPrefix(kv, prefix); ok {
			return v
		}
	}
	return ""
}
