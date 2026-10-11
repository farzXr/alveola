package testkit

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// StepCAImage — удостоверяющий центр устройств (13a-technology-stack.md,
// раздел 11.1; R1.1.1). Версия та же, что в deploy/staging/step-ca.yaml и
// deploy/compose.
const StepCAImage = "smallstep/step-ca:0.30.2"

// StepCAProvisioner — имя провизионера JWK, которым приложение выпускает
// и отзывает сертификаты устройств (deploy/step-ca/ca.json).
const StepCAProvisioner = "alveola-provisioning"

// StepCAServer — step-ca, общий для всех тестов пакета, с конфигурацией
// deploy/step-ca (ca.json, шаблон device.tpl) и промежуточным центром
// устройств PKI теста (PKI). База — встроенная (badger) в контейнере: в
// кластере — PostgreSQL (deploy/staging/step-ca.yaml), но шаблон
// сертификата и правила провизионера от базы не зависят.
type StepCAServer struct {
	// URL — https://localhost:порт: адрес API (конфигурация
	// provisioning.ca_url приложения). Имя localhost — в dnsNames центра,
	// по нему же проверяется аудитория одноразовых токенов.
	URL string
	// RootFile — корень устройств: им клиент проверяет сертификат TLS
	// центра (provisioning.ca_root_file).
	RootFile string
	// Provisioner — имя провизионера, ProvisionerKey — его закрытый ключ
	// JWK (provisioning.ca_provisioner, provisioning.ca_provisioner_key).
	Provisioner    string
	ProvisionerKey string
	// PKI — PKI теста, промежуточный центр которой держит step-ca.
	PKI *TestPKI
}

var stepCAStart = sync.OnceValues(startStepCA)

// StepCA возвращает адрес step-ca, запуская его при первом обращении.
func StepCA(t testing.TB) StepCAServer {
	t.Helper()
	p := PKI(t)
	s, err := stepCAStart()
	if err != nil {
		t.Fatalf("testkit: запуск step-ca: %v", err)
	}
	s.PKI = p
	return s
}

// StepCAConfig — ca.json для PKI p из шаблона deploy/step-ca/ca.json:
// имена центра dnsNames, база db, открытый ключ провизионера и адрес
// списка отзыва p.CRLURL (R1.1.5). Тот же шаблон заполняет
// deploy/staging/install.sh.
func StepCAConfig(root string, p *TestPKI, dnsNames []string, db string) (string, error) {
	tmpl, err := os.ReadFile(filepath.Clean(filepath.Join(root, "deploy", "step-ca", "ca.json")))
	if err != nil {
		return "", err
	}
	names := `["` + strings.Join(dnsNames, `", "`) + `"]`
	r := strings.NewReplacer(`"@DNS_NAMES@"`, names, `"@DB@"`, db, `"@PROVISIONER_KEY@"`, p.ProvisionerPub, `@CRL_URL@`, p.CRLURL)
	return r.Replace(string(tmpl)), nil
}

func startStepCA() (StepCAServer, error) {
	p, err := pkiOnce()
	if err != nil {
		return StepCAServer{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	root, err := repoRoot()
	if err != nil {
		return StepCAServer{}, err
	}
	cfg, err := StepCAConfig(root, p, []string{"localhost", "127.0.0.1"},
		`{"type": "badgerv2", "dataSource": "/home/step/db"}`)
	if err != nil {
		return StepCAServer{}, err
	}
	file := func(host, ctr string) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{HostFilePath: host, ContainerFilePath: ctr, FileMode: 0o644}
	}
	c, err := testcontainers.Run(ctx, StepCAImage,
		testcontainers.WithExposedPorts("9000/tcp"),
		// Ключ промежуточного центра теста не зашифрован, и файла пароля
		// нет: команда образа по умолчанию требует --password-file.
		testcontainers.WithCmd("/usr/local/bin/step-ca", "/home/step/config/ca.json"),
		testcontainers.WithFiles(
			file(p.File(PKIFileDeviceRoot), "/home/step/certs/device-root.crt"),
			file(p.File(PKIFileDeviceIssuing), "/home/step/certs/device-issuing.crt"),
			file(p.File(PKIFileDeviceIssuingKey), "/home/step/secrets/device-issuing.key"),
			file(filepath.Join(root, "deploy", "step-ca", "device.tpl"), "/home/step/templates/device.tpl"),
		),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader: strings.NewReader(cfg), ContainerFilePath: "/home/step/config/ca.json", FileMode: 0o644,
		}),
		// Строка журнала появляется, когда центр загрузил конфигурацию,
		// ключи и шаблон и принимает соединения.
		testcontainers.WithWaitStrategy(wait.ForLog("Serving HTTPS on :9000")),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return StepCAServer{}, fmt.Errorf("контейнер %s: %w", StepCAImage, err)
	}
	port, err := c.MappedPort(ctx, "9000/tcp")
	if err != nil {
		return StepCAServer{}, err
	}
	return StepCAServer{
		URL:            "https://" + net.JoinHostPort("localhost", port.Port()),
		RootFile:       p.File(PKIFileDeviceRoot),
		Provisioner:    StepCAProvisioner,
		ProvisionerKey: p.ProvisionerKey,
	}, nil
}
