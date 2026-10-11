package domain

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// MinRSABits — наименьшая длина ключа RSA: ключи устройства — RSA-3072
// (решение R1.0.3: заводской — в периферии DS ESP32-S3, операционный
// порождается на устройстве заново при каждом выпуске и ротации); 10f/02,
// IssueInput.Validate: «не короче P-256 либо RSA-3072».
const MinRSABits = 3072

// CSRError — запрос на сертификат отвергнут: код причины (поле Code
// ответа 422) и пояснение. Отказ — не ошибка платформы, а неверный вход.
type CSRError struct {
	Code   string
	Detail string
}

func (e *CSRError) Error() string { return "запрос на сертификат: " + e.Detail }

// Коды причин отказа запроса на сертификат.
const (
	CSRInvalidFormat = "invalid-format"
	CSRBadSignature  = "bad-signature"
	CSRWeakKey       = "weak-key"
	CSRWrongSubject  = "wrong-subject"
	CSRExtensions    = "extensions-not-allowed"
)

func csrError(code, format string, args ...any) error {
	return &CSRError{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// IsCSRError — err вызван отказом запроса на сертификат.
func IsCSRError(err error) (*CSRError, bool) {
	var e *CSRError
	ok := errors.As(err, &e)
	return e, ok
}

// ParseCSR разбирает запрос на сертификат устройства deviceID (PKCS#10 в
// PEM) и проверяет его по правилам 10f/02 (IssueInput.Validate):
//
//  1. подпись запроса — открытым ключом из самого запроса: только она
//     доказывает, что отправитель владеет закрытым ключом (M-17,
//     TC-FR13-01); разбор без неё завершается успешно, и пропуск
//     CheckSignature — типичная ошибка;
//  2. ключ — RSA не короче MinRSABits либо ECDSA P-256/P-384;
//  3. общее имя — идентификатор устройства, и ничего больше в имени
//     субъекта нет;
//  4. запрошенных расширений нет: профиль сертификата задаёт центр, а не
//     устройство.
func ParseCSR(raw []byte, deviceID uuid.UUID) (*x509.CertificateRequest, error) {
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		return nil, csrError(CSRInvalidFormat, "ожидается PEM с блоком CERTIFICATE REQUEST")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, csrError(CSRInvalidFormat, "запрос не разбирается: %v", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, csrError(CSRBadSignature, "подпись запроса не проверяется его ключом")
	}
	if err := checkKey(csr.PublicKey); err != nil {
		return nil, err
	}
	name := csr.Subject
	if name.CommonName != deviceID.String() || len(name.Names) != 1 {
		return nil, csrError(CSRWrongSubject, "имя субъекта запроса — только CN, равный идентификатору устройства")
	}
	if len(csr.Extensions) != 0 {
		return nil, csrError(CSRExtensions, "запрос не должен содержать расширений: профиль сертификата задаёт центр")
	}
	return csr, nil
}

// checkKey — алгоритм и длина ключа.
func checkKey(pub any) error {
	switch k := pub.(type) {
	case *rsa.PublicKey:
		if k.N.BitLen() < MinRSABits {
			return csrError(CSRWeakKey, "ключ RSA %d бит: нужно не меньше %d", k.N.BitLen(), MinRSABits)
		}
		return nil
	case *ecdsa.PublicKey:
		if k.Curve != elliptic.P256() && k.Curve != elliptic.P384() {
			return csrError(CSRWeakKey, "кривая ECDSA %s: допустимы P-256 и P-384", k.Curve.Params().Name)
		}
		return nil
	default:
		return csrError(CSRWeakKey, "ключ %T: допустимы RSA и ECDSA", pub)
	}
}
