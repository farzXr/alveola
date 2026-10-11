package domain

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
)

// FactoryCertLifetime — срок заводского сертификата по умолчанию: срок
// жизни устройства. Устройство может годами лежать на складе до первого
// включения, и bootstrap обязан пройти и тогда (deploy/pki/pki.sh,
// FACTORY_CERT_HOURS).
const FactoryCertLifetime = 10 * 365 * 24 * time.Hour

// Identity — идентичность устройства из ПРОВЕРЕННОГО заводского
// сертификата (10f/01, DeviceIdentity; M-16): идентификатор — общее имя,
// серийный номер — атрибут serialNumber имени субъекта, отпечаток —
// SHA-256 сертификата. Из тела запроса идентичность не берётся никогда
// (T-13).
type Identity struct {
	DeviceID           uuid.UUID
	SerialNumber       string
	FactoryFingerprint [32]byte
}

// ErrFactoryProfile — сертификат проверен TLS, но не соответствует
// профилю заводского сертификата (deploy/pki/factory.tpl).
var ErrFactoryProfile = errors.New("сертификат не соответствует профилю заводского")

// IdentityFromFactory извлекает идентичность из заводского сертификата.
// Цепочку и срок проверяет TLS-стек; здесь — только профиль.
func IdentityFromFactory(cert *x509.Certificate) (Identity, error) {
	id, err := uuid.Parse(cert.Subject.CommonName)
	if err != nil || cert.Subject.CommonName != id.String() {
		return Identity{}, fmt.Errorf("%w: общее имя не идентификатор устройства", ErrFactoryProfile)
	}
	serial := strings.TrimSpace(cert.Subject.SerialNumber)
	if serial == "" {
		return Identity{}, fmt.Errorf("%w: нет серийного номера", ErrFactoryProfile)
	}
	return Identity{DeviceID: id, SerialNumber: serial, FactoryFingerprint: sha256.Sum256(cert.Raw)}, nil
}

// FactoryTemplate — профиль заводского сертификата: общее имя —
// идентификатор устройства, serialNumber — серийный номер, назначение —
// аутентификация клиента. Тот же, что deploy/pki/factory.tpl, которым
// выпускает станция производства.
func FactoryTemplate(deviceID uuid.UUID, serial string, pub crypto.PublicKey, notBefore, notAfter time.Time) *x509.Certificate {
	usage := x509.KeyUsageDigitalSignature
	if _, ok := pub.(*rsa.PublicKey); ok {
		usage |= x509.KeyUsageKeyEncipherment
	}
	return &x509.Certificate{
		Subject:     pkix.Name{CommonName: deviceID.String(), SerialNumber: serial},
		NotBefore:   notBefore,
		NotAfter:    notAfter,
		KeyUsage:    usage,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
}

// SignFactoryCertificate выпускает заводской сертификат устройства
// deviceID по запросу csr (PEM) заводским промежуточным центром ca. Для
// стендов и тестов (симулятор устройства, E2E, нагрузка): на производстве
// выпускает станция процедурой deploy/pki/pki.sh factory-cert с тем же
// профилем и теми же проверками запроса.
func SignFactoryCertificate(ca *x509.Certificate, caKey crypto.Signer, csrPEM []byte, deviceID uuid.UUID,
	serial string, now time.Time, lifetime time.Duration) (*x509.Certificate, error) {
	csr, err := ParseCSR(csrPEM, deviceID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(serial) == "" {
		return nil, errors.New("заводской сертификат: пустой серийный номер")
	}
	sn, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	notAfter := now.Add(lifetime)
	if notAfter.After(ca.NotAfter) {
		notAfter = ca.NotAfter
	}
	tmpl := FactoryTemplate(deviceID, serial, csr.PublicKey, now.Add(-time.Minute), notAfter)
	tmpl.SerialNumber = sn
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, csr.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("заводской сертификат: %w", err)
	}
	return x509.ParseCertificate(der)
}
