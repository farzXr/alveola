// Package assembly — сборка модуля Device Provisioning из его адаптеров
// (R2.5.5): одна на процесс serve монолита и на выделенный сервис devices
// (cmd/devices) — выпуск, отзыв и ротация сертификатов, список отзыва,
// очередь заданий схемы devices, сервер обновления прошивки, точка входа
// устройств и проверка сертификата сессии перед hook брокера.
package assembly

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sync/errgroup"

	"alveola/internal/device/provisioning/adapter/brokerhook"
	provisioningbus "alveola/internal/device/provisioning/adapter/bus"
	"alveola/internal/device/provisioning/adapter/crl"
	"alveola/internal/device/provisioning/adapter/emqx"
	"alveola/internal/device/provisioning/adapter/expiry"
	provisioninghttp "alveola/internal/device/provisioning/adapter/httpin"
	provisioningjobs "alveola/internal/device/provisioning/adapter/jobs"
	provisioningrepo "alveola/internal/device/provisioning/adapter/repo"
	"alveola/internal/device/provisioning/adapter/stepca"
	provisioningapp "alveola/internal/device/provisioning/app"
	"alveola/internal/device/provisioning/app/ota"
	"alveola/internal/device/provisioning/app/pki"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/objectstore"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
)

// Outbox — исходящая таблица модулей устройств (общее ядро с Device
// Identity): события device.certificate.revoked.
const Outbox = outbox.Table("devices")

// Bus — шина процесса: подписки и публикатор исходящей таблицы.
type Bus interface {
	msgbus.Subscriber
	Publisher(t outbox.Table) (msgbus.Publisher, error)
}

// DeviceServer — точка входа устройств device.<домен> (provisioning.addr,
// R1.1.2); без адреса — выключена (srv == nil).
type DeviceServer struct{ srv *httpx.Server }

// Serve выполняет слушатель до отмены ctx; выключенная точка входа ждёт
// отмены, чтобы группа слушателей останавливалась одинаково.
func (d DeviceServer) Serve(ctx context.Context) error {
	if d.srv == nil {
		<-ctx.Done()
		return nil
	}
	return d.srv.Serve(ctx)
}

// Addr — фактический адрес слушателя; пусто — выключен или ещё не открыт.
func (d DeviceServer) Addr() string {
	if d.srv == nil {
		return ""
	}
	return d.srv.Addr()
}

// NewDeviceServer — точка входа устройств (решение Р-9): HTTPS с
// обязательным сертификатом клиента заводской иерархии либо иерархии
// устройств (provisioning.factory_ca_file, device_ca_file), сертификат
// сервера — из файлов с перечитыванием при продлении, протокол PROXY от
// балансировщика (provisioning.proxy_protocol), пределы частоты первичного
// выпуска — общим ограничителем на Redis. Файлы проверяются здесь, при
// запуске: в загрузке конфигурации их нет (задача миграций файлов PKI не
// монтирует).
func NewDeviceServer(cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter,
	limiter *ratelimit.Limiter, provisioning Provisioning) (DeviceServer, error) {
	p := cfg.Provisioning
	if p.Addr == "" {
		tel.Logger.Info("точка входа устройств выключена: provisioning.addr не задан")
		return DeviceServer{}, nil
	}
	factory, err := os.ReadFile(filepath.Clean(p.FactoryCAFile))
	if err != nil {
		return DeviceServer{}, fmt.Errorf("provisioning.factory_ca_file: %w", err)
	}
	device, err := os.ReadFile(filepath.Clean(p.DeviceCAFile))
	if err != nil {
		return DeviceServer{}, fmt.Errorf("provisioning.device_ca_file: %w", err)
	}
	trust, err := provisioninghttp.NewTrust(factory, device)
	if err != nil {
		return DeviceServer{}, err
	}
	tlsCfg, err := provisioninghttp.ServerTLS(p.CertFile, p.KeyFile, trust)
	if err != nil {
		return DeviceServer{}, err
	}
	opts := []httpx.ServerOption{httpx.WithTLS(tlsCfg)}
	if p.ProxyProtocol {
		trusted, err := httpx.ParseTrustedProxies(cfg.HTTP.TrustedProxies)
		if err != nil {
			return DeviceServer{}, fmt.Errorf("http.trusted_proxies: %w", err)
		}
		wrap, err := provisioninghttp.ProxyListener(trusted)
		if err != nil {
			return DeviceServer{}, err
		}
		opts = append(opts, httpx.WithListener(wrap))
	}
	mux := http.NewServeMux()
	dopts := provisioninghttp.Options{
		Provisioning: provisioning.Port, Trust: trust, Limiter: limiter, Problems: pw, Logger: tel.Logger,
	}
	// Сервер OTA (R1.2.1) — только с бакетом образов: интерфейс с
	// nil-указателем внутри был бы «включённым» сервером, падающим на
	// первой проверке.
	if provisioning.Firmware != nil {
		dopts.Firmware = provisioning.Firmware
	}
	mux.Handle(provisioninghttp.BaseURL+"/", provisioninghttp.Handler(dopts))
	// Адрес клиента — адрес соединения (после протокола PROXY):
	// X-Forwarded-For здесь не ставит никто, и доверять ему нельзя.
	h := httpx.Chain(mux,
		httpx.Recoverer(pw, tel.Logger),
		httpx.RequestID(),
		httpx.ClientIP(nil),
		httpx.Trace(mux, tel),
		httpx.AccessLog(tel.Logger),
	)
	return DeviceServer{httpx.NewServer("device", p.Addr, h, cfg.HTTP, tel.Logger, opts...)}, nil
}

// Provisioning — модуль device/provisioning: порт выпуска, отзыва и
// ротации (R1.1.3, R1.1.5, R1.1.6), точка публикации списка отзыва
// (служебный слушатель, /pki/device.crl) и очередь заданий схемы devices
// (окно перекрытия ротации) со своими циклами. Без точки входа устройств
// (provisioning.addr пуст) модуль не собирается: поля nil.
type Provisioning struct {
	Port provisioningport.DeviceProvisioning
	CRL  *crl.Publisher
	Jobs *jobs.Client
	// Firmware — сервер обновления прошивки (R1.2.1); nil без
	// firmware.bucket.
	Firmware *ota.Service
}

// Run обновляет список отзыва и выполняет задания до отмены ctx;
// выключенный модуль ждёт отмены.
func (p Provisioning) Run(ctx context.Context) error {
	if p.CRL == nil {
		<-ctx.Done()
		return nil
	}
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return p.CRL.Run(gctx) })
	g.Go(func() error { return p.Jobs.Run(gctx) })
	return g.Wait()
}

// Hook — авторизационный hook брокера с проверкой сертификата сессии
// (R1.1.6, adapter/brokerhook) перед hook конвейера приёма; без модуля —
// hook конвейера как есть.
func (p Provisioning) Hook(next http.Handler, logger *slog.Logger) http.Handler {
	if p.Port == nil {
		return next
	}
	return brokerhook.Guard(p.Port, next, logger)
}

// New — модуль device/provisioning: выпуск операционных
// сертификатов удостоверяющим центром step-ca от имени провизионера JWK,
// реестр devices.device_certificates (строка И-10; R1.1.3) и отзыв
// (R1.1.5): подписка provisioning.revocations на device.binding.changed,
// публикация списка отзыва брокеру, запрет и разрыв сессии через HTTP API
// брокера; ротация (R1.1.6) с заданием окна перекрытия; отзыв по запросу
// организации с событием device.certificate.revoked (R1.6.2). Корень и
// ключ провизионера читаются здесь: ошибка — отказ запуска, а не отказ
// первого выпуска.
func New(cfg config.Config, pool *pg.Pool, bus Bus, clk clock.Clock,
	tel *otel.Telemetry) (Provisioning, error) {
	p := cfg.Provisioning
	if p.Addr == "" {
		return Provisioning{}, nil
	}
	client, err := StepCA(p, clk)
	if err != nil {
		return Provisioning{}, err
	}
	publisher, err := crl.NewPublisher(pool, client, provisioningrepo.CRLs{}, clk, crl.DefaultInterval,
		tel.MeterProvider, tel.Logger)
	if err != nil {
		return Provisioning{}, err
	}
	broker, err := emqx.New(emqx.Config{URL: p.BrokerAPIURL, Key: p.BrokerAPIKey, Secret: p.BrokerAPISecret.Reveal()})
	if err != nil {
		return Provisioning{}, err
	}
	authority := stepca.NewAuthority(client)
	repo := provisioningrepo.Certificates{}
	issuer := pki.NewIssuer(pool, repo, authority, p.CertificateTTL, clk, tel.Logger)
	revoker := pki.NewRevoker(pool, repo, authority, publisher, broker, p.RevocationBanTTL, clk, tel.Logger)
	// Отзыв по запросу организации публикует device.certificate.revoked
	// в devices.outbox (R1.6.2).
	events, err := bus.Publisher(Outbox)
	if err != nil {
		return Provisioning{}, err
	}
	revoker.SetEvents(events)
	rotator := pki.NewRotator(pool, repo, authority, publisher, revoker, p.CertificateTTL, p.RotationOverlap, clk, tel.Logger)
	svc := provisioningapp.New(issuer, revoker, rotator, p.MQTTURL, clk)
	if err := bus.Subscribe(provisioningbus.NewRevocations(svc).Subscription()); err != nil {
		return Provisioning{}, err
	}
	// Очередь схемы devices (R1.1.6): окно перекрытия ротации — задание
	// раз в час, его ставит лидер очереди.
	queue, err := jobs.New(pool, jobs.Config{Schema: "devices", Logger: tel.Logger})
	if err != nil {
		return Provisioning{}, err
	}
	if err := provisioningjobs.Register(queue, rotator); err != nil {
		return Provisioning{}, err
	}
	firmware, err := Firmware(cfg, pool, clk, tel)
	if err != nil {
		return Provisioning{}, err
	}
	// Сроки действия PKI устройств (R1.7.3): центры набора доверия иерархии
	// устройств (AL-CA-EXPIRY) и истекающие операционные сертификаты
	// (AL-CERT-EXPIRY).
	bundle, err := os.ReadFile(filepath.Clean(p.DeviceCAFile))
	if err != nil {
		return Provisioning{}, fmt.Errorf("provisioning.device_ca_file: %w", err)
	}
	cas, err := expiry.ParseCAs(bundle)
	if err != nil {
		return Provisioning{}, fmt.Errorf("provisioning.device_ca_file: %w", err)
	}
	if err := expiry.Register(tel.MeterProvider, cas, expiry.Counting(pool, provisioningrepo.Expiry{}, clk), tel.Logger); err != nil {
		return Provisioning{}, err
	}
	return Provisioning{Port: svc, CRL: publisher, Jobs: queue, Firmware: firmware}, nil
}

// Firmware — сервер обновления прошивки по воздуху (R1.2.1): бакет
// образов firmware.bucket в объектном хранилище objectstore; без бакета —
// nil (проверка обновления отвечает «обновлений нет»).
func Firmware(cfg config.Config, pool *pg.Pool, clk clock.Clock, tel *otel.Telemetry) (*ota.Service, error) {
	if cfg.Firmware.Bucket == "" {
		tel.Logger.Info("обновление прошивки выключено: firmware.bucket не задан")
		return nil, nil
	}
	bucket, err := objectstore.Open(cfg.ObjectStore, cfg.Firmware.Bucket)
	if err != nil {
		return nil, err
	}
	// В dev бакет создаёт само приложение (RustFS из deploy/compose); в
	// staging и prod его создаёт администратор с версионированием, и
	// недоступность хранилища при запуске — предупреждение, а не отказ:
	// остальной платформе хранилище не нужно.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if cfg.App.Env == "dev" {
		err = bucket.Create(ctx)
	} else {
		err = bucket.Check(ctx)
	}
	if err != nil {
		tel.Logger.Warn("обновление прошивки: бакет образов недоступен", "bucket", cfg.Firmware.Bucket, "err", err)
	}
	return ota.New(pool, provisioningrepo.Firmware{}, bucket, cfg.Firmware.MaxAttempts, clk, tel.Logger), nil
}

// StepCA — клиент step-ca из provisioning.ca_*: корень устройств и ключ
// провизионера — файлы.
func StepCA(p config.Provisioning, clk clock.Clock) (*stepca.Client, error) {
	root, err := os.ReadFile(filepath.Clean(p.CARootFile))
	if err != nil {
		return nil, fmt.Errorf("provisioning.ca_root_file: %w", err)
	}
	key, err := os.ReadFile(filepath.Clean(p.CAProvisionerKeyFile))
	if err != nil {
		return nil, fmt.Errorf("provisioning.ca_provisioner_key_file: %w", err)
	}
	return stepca.New(stepca.Config{URL: p.CAURL, RootPEM: root, Provisioner: p.CAProvisioner, Key: string(key), Clock: clk})
}

// Replayer — повтор отзывов в step-ca после восстановления его базы
// (alveola device replay-revocations, R1.1.5); nil — provisioning.ca_url
// не задан. Брокер не нужен: запрет и разрыв сессии выполнены при
// исходном отзыве, а список отзыва точка публикации перечитывает из базы.
func Replayer(pool *pg.Pool, p config.Provisioning, clk clock.Clock) (*pki.Revoker, error) {
	if p.CAURL == "" {
		return nil, nil
	}
	client, err := StepCA(p, clk)
	if err != nil {
		return nil, err
	}
	publisher, err := crl.NewPublisher(pool, client, provisioningrepo.CRLs{}, clk, 0, nil, nil)
	if err != nil {
		return nil, err
	}
	return pki.NewRevoker(pool, provisioningrepo.Certificates{}, stepca.NewAuthority(client), publisher, nil,
		0, clk, nil), nil
}
