// Package httpin — точка входа устройств device.<домен> (решение Р-9;
// R1.1.2): HTTPS с взаимной аутентификацией по сертификату, отдельный
// слушатель процесса serve (provisioning.addr), к которому TLS доходит
// без терминации (Traefik, TCP с пропуском TLS по имени SNI). Обслуживает
// только две операции контракта сервера device: первичный выпуск
// сертификата по заводскому (bootstrapDevice, R1.1.3) и ротацию по
// действующему операционному (rotateDeviceCertificate, R1.1.6).
//
// Сертификат клиента проверяет TLS-стек, а не прикладной код (10f/01,
// конфигурация TLS точки входа): прикладной код только определяет, какой
// иерархией он выпущен, и извлекает из него идентичность.
package httpin

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"sync"
)

// ChainKind — какой иерархией выпущен проверенный сертификат клиента.
type ChainKind int

// Иерархии сертификатов устройств (deploy/pki/pki.sh).
const (
	// ChainUnknown — цепочка не проверена либо ведёт к неизвестному якорю.
	ChainUnknown ChainKind = iota
	// ChainFactory — заводской сертификат: основание первичного выпуска.
	ChainFactory
	// ChainOperational — операционный сертификат: основание ротации.
	ChainOperational
)

func (k ChainKind) String() string {
	switch k {
	case ChainFactory:
		return "factory"
	case ChainOperational:
		return "operational"
	case ChainUnknown:
		return "unknown"
	default:
		return "unknown"
	}
}

// Trust — якоря доверия точки входа: заводская иерархия (factory-ca.pem)
// и иерархия устройств (device-ca.pem, тот же набор, что у брокера).
type Trust struct {
	pool        *x509.CertPool
	factory     map[string]bool
	operational map[string]bool
}

// ErrNoCertificates — в наборе доверия нет сертификатов.
var ErrNoCertificates = errors.New("httpin: в наборе доверия нет сертификатов")

// NewTrust разбирает наборы доверия (PEM): заводской и устройств.
// Иерархии не пересекаются (отдельные корни, R1.1.1); сертификат в обоих
// наборах — ошибка конфигурации: по нему нельзя отличить заводской
// сертификат от операционного.
func NewTrust(factoryPEM, devicePEM []byte) (*Trust, error) {
	t := &Trust{pool: x509.NewCertPool(), factory: map[string]bool{}, operational: map[string]bool{}}
	for _, set := range []struct {
		pem  []byte
		into map[string]bool
		name string
	}{{factoryPEM, t.factory, "заводской"}, {devicePEM, t.operational, "устройств"}} {
		certs, err := parseCerts(set.pem)
		if err != nil {
			return nil, fmt.Errorf("httpin: набор доверия %s: %w", set.name, err)
		}
		for _, c := range certs {
			set.into[string(c.Raw)] = true
			t.pool.AddCert(c)
		}
	}
	for raw := range t.factory {
		if t.operational[raw] {
			return nil, errors.New("httpin: один сертификат в заводском наборе и в наборе устройств")
		}
	}
	return t, nil
}

func parseCerts(raw []byte) ([]*x509.Certificate, error) {
	var out []*x509.Certificate
	for {
		var block *pem.Block
		block, raw = pem.Decode(raw)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, ErrNoCertificates
	}
	return out, nil
}

// Classify определяет иерархию проверенного сертификата клиента по
// якорю его цепочки. Цепочки строит TLS-стек (VerifiedChains): якорь —
// последний сертификат цепочки, найденный в наборе доверия.
func (t *Trust) Classify(state *tls.ConnectionState) (ChainKind, *x509.Certificate) {
	if state == nil || len(state.VerifiedChains) == 0 {
		return ChainUnknown, nil
	}
	for _, chain := range state.VerifiedChains {
		anchor := chain[len(chain)-1].Raw
		switch {
		case t.factory[string(anchor)]:
			return ChainFactory, chain[0]
		case t.operational[string(anchor)]:
			return ChainOperational, chain[0]
		}
	}
	return ChainUnknown, nil
}

// ServerTLS — конфигурация TLS точки входа (10f/01): сертификат клиента
// обязателен и проверяется по обоим наборам доверия; назначение ключа
// clientAuth проверяет TLS-стек. TLS 1.2 — нижняя граница, а не 1.3, как
// в 10f/01: периферия DS ESP32-S3 подписывает только RSA PKCS#1 v1.5, а
// в TLS 1.3 подпись клиента RSA — только PSS (R1.0.3; прошивка R1.1.7
// ограничивает себя TLS 1.2). Наборы шифров TLS 1.2 — только ECDHE с
// AEAD.
//
// Сертификат сервера читается из файлов при каждом рукопожатии, если они
// изменились: cert-manager продлевает его без перезапуска процесса.
func ServerTLS(certFile, keyFile string, trust *Trust) (*tls.Config, error) {
	r := &certReloader{certFile: certFile, keyFile: keyFile}
	if _, err := r.get(); err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		CipherSuites: []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305,
		},
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  trust.pool,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return r.get()
		},
	}, nil
}

// certReloader — сертификат сервера из файлов с перечитыванием при
// изменении времени изменения либо размера любого из них.
type certReloader struct {
	certFile, keyFile string

	mu    sync.Mutex
	cert  *tls.Certificate
	stamp string
}

func (r *certReloader) get() (*tls.Certificate, error) {
	stamp, err := fileStamp(r.certFile, r.keyFile)
	if err != nil {
		return nil, fmt.Errorf("httpin: сертификат сервера: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cert != nil && stamp == r.stamp {
		return r.cert, nil
	}
	c, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		if r.cert != nil {
			// Файлы меняются не атомарно: пока пара не согласована,
			// действует прежний сертификат.
			return r.cert, nil
		}
		return nil, fmt.Errorf("httpin: сертификат сервера: %w", err)
	}
	r.cert, r.stamp = &c, stamp
	return r.cert, nil
}

func fileStamp(paths ...string) (string, error) {
	var s string
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return "", err
		}
		s += fmt.Sprintf("%s:%d:%d;", p, fi.ModTime().UnixNano(), fi.Size())
	}
	return s, nil
}
