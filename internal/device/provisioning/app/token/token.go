// Package token — токены устройств тестового контура (R0.3.3;
// 16-roadmap-backlog.md, раздел 2.1: «Аутентификация устройств — токен в
// тестовом контуре» на R0, mTLS с R1).
//
// Токен — JWT с подписью HMAC-SHA256: subject — идентификатор устройства,
// срок действия обязателен. Брокер (deploy/emqx/emqx.conf) проверяет
// подпись тем же секретом и требует, чтобы subject совпадал с
// идентификатором клиента MQTT; ACL брокера по идентификатору клиента
// допускает публикацию только в собственные топики устройства.
//
// Почему JWT, а не учётная запись во встроенной базе брокера или
// HTTP-проверка в приложении: токен проверяется брокером без состояния и
// без обращения к приложению (подключение устройства не зависит от
// доступности монолита), имеет срок действия, а выпуск не требует
// доступа к API брокера. На R1.1.4 идентичность устройства переходит в
// сертификат (CN = device_id), и пакет удаляется вместе со слушателем
// токенов; ACL не меняется.
//
// Выпуск — служебная подкоманда alveola device token (cmd/alveola).
// Метода в портах модуля у него нет: в контракте DeviceProvisioningService
// токенов нет.
package token

import (
	"errors"
	"fmt"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"

	"alveola/internal/platform/clock"
)

// MinSecretLen — наименьшая длина секрета: ключ HS256 короче размера
// хеша (32 байта) ослабляет подпись, и JOSE его не принимает.
const MinSecretLen = 32

// IssuerName — издатель токенов (утверждение iss).
const IssuerName = "alveola"

// ErrWeakSecret — секрет короче MinSecretLen.
var ErrWeakSecret = errors.New("token: секрет токенов устройств короче 32 байт")

// Token — выпущенный токен.
type Token struct {
	// Value — компактная сериализация JWT: её устройство передаёт в поле
	// пароля CONNECT.
	Value     string
	ExpiresAt time.Time
}

// Service выпускает токены.
type Service struct {
	signer jose.Signer
	ttl    time.Duration
	clock  clock.Clock
}

// New возвращает издателя с секретом secret и сроком действия ttl.
func New(secret []byte, ttl time.Duration, clk clock.Clock) (*Service, error) {
	if len(secret) < MinSecretLen {
		return nil, ErrWeakSecret
	}
	if ttl <= 0 {
		return nil, errors.New("token: срок действия токена должен быть положительным")
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: secret},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return nil, fmt.Errorf("token: подпись: %w", err)
	}
	return &Service{signer: signer, ttl: ttl, clock: clk}, nil
}

// Issue выпускает токен устройства deviceID.
func (s *Service) Issue(deviceID uuid.UUID) (Token, error) {
	if deviceID == uuid.Nil {
		return Token{}, errors.New("token: идентификатор устройства не задан")
	}
	now := s.clock.Now()
	expires := now.Add(s.ttl).Truncate(time.Second)
	value, err := jwt.Signed(s.signer).Claims(jwt.Claims{
		Issuer:   IssuerName,
		Subject:  deviceID.String(),
		IssuedAt: jwt.NewNumericDate(now),
		Expiry:   jwt.NewNumericDate(expires),
	}).Serialize()
	if err != nil {
		return Token{}, fmt.Errorf("token: выпуск: %w", err)
	}
	return Token{Value: value, ExpiresAt: expires}, nil
}
