package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	provisioninghttp "alveola/internal/device/provisioning/adapter/httpin"
	provisioningrepo "alveola/internal/device/provisioning/adapter/repo"
	"alveola/internal/device/provisioning/adapter/stepca"
	provisioningapp "alveola/internal/device/provisioning/app"
	"alveola/internal/device/provisioning/app/pki"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
)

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

// newDeviceServer — точка входа устройств (решение Р-9): HTTPS с
// обязательным сертификатом клиента заводской иерархии либо иерархии
// устройств (provisioning.factory_ca_file, device_ca_file), сертификат
// сервера — из файлов с перечитыванием при продлении, протокол PROXY от
// балансировщика (provisioning.proxy_protocol), пределы частоты первичного
// выпуска — общим ограничителем на Redis. Файлы проверяются здесь, при
// запуске: в загрузке конфигурации их нет (задача миграций файлов PKI не
// монтирует).
func newDeviceServer(cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter,
	limiter *ratelimit.Limiter, provisioning provisioningport.DeviceProvisioning) (DeviceServer, error) {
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
	mux.Handle(provisioninghttp.BaseURL+"/", provisioninghttp.Handler(provisioninghttp.Options{
		Provisioning: provisioning, Trust: trust, Limiter: limiter, Problems: pw, Logger: tel.Logger,
	}))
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

// newProvisioning — модуль device/provisioning (R1.1.3): выпуск
// операционных сертификатов удостоверяющим центром step-ca от имени
// провизионера JWK, реестр devices.device_certificates (строка И-10).
// Без точки входа устройств (provisioning.addr пуст) модуль не нужен —
// nil. Корень и ключ провизионера читаются здесь: ошибка — отказ запуска,
// а не отказ первого выпуска.
func newProvisioning(cfg config.Config, pool *pg.Pool, clk clock.Clock,
	tel *otel.Telemetry) (provisioningport.DeviceProvisioning, error) {
	p := cfg.Provisioning
	if p.Addr == "" {
		return nil, nil
	}
	root, err := os.ReadFile(filepath.Clean(p.CARootFile))
	if err != nil {
		return nil, fmt.Errorf("provisioning.ca_root_file: %w", err)
	}
	key, err := os.ReadFile(filepath.Clean(p.CAProvisionerKeyFile))
	if err != nil {
		return nil, fmt.Errorf("provisioning.ca_provisioner_key_file: %w", err)
	}
	client, err := stepca.New(stepca.Config{URL: p.CAURL, RootPEM: root, Provisioner: p.CAProvisioner, Key: string(key), Clock: clk})
	if err != nil {
		return nil, err
	}
	issuer := pki.NewIssuer(pool, provisioningrepo.Certificates{}, stepca.NewAuthority(client), p.CertificateTTL, clk, tel.Logger)
	return provisioningapp.New(issuer, p.MQTTURL), nil
}
