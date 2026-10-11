// Команда devicesim — тестовое устройство без железа (R0.3.10, R1.1.4):
// получает операционный сертификат первичным выпуском по заводскому
// (точка входа устройств, R1.1.3) и публикует показания и признак живости
// в слушатель устройств EMQX по взаимной аутентификации TLS.
//
// Стенд dev (make up, make run): заводской сертификат выпускается
// заводским центром стенда (deploy/compose/pki) прямо в симуляторе:
//
//	go run ./cmd/alveola device import --file batch.csv     # → device_id
//	go run ./test/devicesim -device <device_id> -serial ALV-0001 -scenario exceed -count 3
//
// Устройство с заводским сертификатом от станции производства —
// -factory-cert/-factory-key; уже выпущенный операционный — -cert/-key.
// Параметры — devicesim -h. Остановка — Ctrl+C или по -count.
package main

import (
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/google/uuid"

	"alveola/test/devicesim/sim"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "devicesim:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("devicesim", flag.ContinueOnError)
	pki := "deploy/compose/pki"
	broker := fs.String("broker", "", "слушатель устройств EMQX (mqtts://host:8883); пусто — адрес из ответа точки входа")
	brokerName := fs.String("broker-name", "", "имя сертификата брокера (port-forward); пусто — хост адреса")
	roots := fs.String("roots", filepath.Join(pki, "server-root.crt"), "корень серверов: доверие к точке входа и брокеру")
	provisioning := fs.String("provisioning", "https://localhost:8443", "точка входа устройств")
	provisioningName := fs.String("provisioning-name", "", "имя сертификата точки входа (port-forward)")
	deviceID := fs.String("device", "", "device_id: заводской сертификат выпускается заводским центром стенда")
	serial := fs.String("serial", "", "серийный номер устройства (с -device)")
	factoryCA := fs.String("factory-ca", filepath.Join(pki, "factory-issuing.crt"), "заводской промежуточный центр стенда (с -device)")
	factoryCAKey := fs.String("factory-ca-key", filepath.Join(pki, "factory-issuing.key"), "его ключ (с -device)")
	factoryCert := fs.String("factory-cert", "", "заводской сертификат с цепочкой (вместо -device)")
	factoryKey := fs.String("factory-key", "", "ключ заводского сертификата")
	certFile := fs.String("cert", "", "операционный сертификат с цепочкой (без первичного выпуска)")
	keyFile := fs.String("key", "", "ключ операционного сертификата")
	interval := fs.Duration("interval", sim.DefaultInterval, "интервал показаний (FR-18: 10s…1h)")
	heartbeat := fs.Duration("heartbeat", sim.HeartbeatPeriod, "период признака живости (FR-18a: 30s)")
	scenario := fs.String("scenario", string(sim.ScenarioNormal), "сценарий значений: normal или exceed")
	count := fs.Int("count", 0, "показаний до остановки; 0 — без предела")
	firmware := fs.String("firmware", "devicesim-0.2.0", "значение firmware_version")
	if err := fs.Parse(args); err != nil {
		return err
	}

	s, err := sim.ParseScenario(*scenario)
	if err != nil {
		return err
	}
	if *interval < sim.MinInterval || *interval > sim.MaxInterval {
		return fmt.Errorf("-interval %v: FR-18 допускает от %v до %v", *interval, sim.MinInterval, sim.MaxInterval)
	}
	pool, err := certPool(*roots)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var op sim.Operational
	switch {
	case *certFile != "":
		cert, err := tls.LoadX509KeyPair(*certFile, *keyFile)
		if err != nil {
			return fmt.Errorf("-cert/-key: %w", err)
		}
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			return err
		}
		id, err := uuid.Parse(leaf.Subject.CommonName)
		if err != nil {
			return fmt.Errorf("CN операционного сертификата — не device_id: %w", err)
		}
		cert.Leaf = leaf
		op = sim.Operational{DeviceID: id, Certificate: cert, TLS: sim.ClientTLS(cert, pool, *brokerName)}
	default:
		factory, err := factoryIdentity(*deviceID, *serial, *factoryCA, *factoryCAKey, *factoryCert, *factoryKey)
		if err != nil {
			return err
		}
		bctx, cancel := context.WithTimeout(ctx, time.Minute)
		op, err = sim.Bootstrap(bctx, sim.BootstrapConfig{URL: *provisioning, ServerName: *provisioningName, Roots: pool,
			Factory: factory, BrokerServerName: *brokerName})
		cancel()
		if err != nil {
			return err
		}
		logger.Info("операционный сертификат получен", "device_id", op.DeviceID, "expires_at", op.ExpiresAt,
			"serial", op.Certificate.Leaf.SerialNumber.Text(16))
	}
	url := *broker
	if url == "" {
		url = op.MQTTURL
	}
	if url == "" {
		return errors.New("нужен -broker: адреса брокера нет (операционный сертификат задан файлом)")
	}
	cfg := sim.Config{
		BrokerURL: url, DeviceID: op.DeviceID, TLS: op.TLS, Interval: *interval, HeartbeatInterval: *heartbeat,
		Scenario: s, Count: *count, FirmwareVersion: *firmware, Logger: logger,
	}
	stats, err := sim.Run(ctx, cfg)
	cfg.Logger.Info("остановка", "telemetry", stats.Telemetry, "heartbeats", stats.Heartbeats)
	return err
}

// factoryIdentity — заводской сертификат: из файлов станции производства
// либо выпущенный заводским центром стенда для устройства deviceID.
func factoryIdentity(deviceID, serial, caFile, caKeyFile, certFile, keyFile string) (sim.FactoryIdentity, error) {
	if certFile != "" {
		c, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return tls.Certificate{}, fmt.Errorf("-factory-cert/-factory-key: %w", err)
		}
		return c, nil
	}
	if deviceID == "" || serial == "" {
		return tls.Certificate{}, errors.New("нужны -device и -serial (заводской центр стенда), -factory-cert/-factory-key либо -cert/-key")
	}
	id, err := uuid.Parse(deviceID)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("-device: %w", err)
	}
	ca, err := tls.LoadX509KeyPair(caFile, caKeyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("-factory-ca/-factory-ca-key: %w", err)
	}
	caCert, err := x509.ParseCertificate(ca.Certificate[0])
	if err != nil {
		return tls.Certificate{}, err
	}
	signer, ok := ca.PrivateKey.(crypto.Signer)
	if !ok {
		return tls.Certificate{}, errors.New("-factory-ca-key: ключ не подписывает")
	}
	return sim.NewFactoryIdentity(caCert, signer, id, serial)
}

func certPool(path string) (*x509.CertPool, error) {
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("-roots: %w", err)
	}
	pool := x509.NewCertPool()
	for rest := raw; ; {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, fmt.Errorf("-roots: %w", err)
		}
		pool.AddCert(c)
	}
	return pool, nil
}
