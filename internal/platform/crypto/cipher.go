package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"

	"alveola/internal/platform/config"
)

// KeySize — длина ключа AES-256 в байтах.
const KeySize = 32

// formatV1 — первый байт шифротекста: AES-256-GCM ключом платформы,
// случайный 96-битный nonce. Следующие форматы (ключ организации, R0.8.1)
// получат другие номера, и Open различит их по первому байту.
const formatV1 byte = 1

// Ошибки пакета.
var (
	// ErrKeySize — ключ не 32 байта.
	ErrKeySize = errors.New("crypto: ключ AES-256 должен быть 32 байта")
	// ErrDecrypt — шифротекст повреждён, не того формата, зашифрован
	// другим ключом или с другими связанными данными. Причина намеренно
	// не уточняется.
	ErrDecrypt = errors.New("crypto: шифротекст не расшифровывается")
)

// Cipher — аутентифицированное шифрование AES-256-GCM. Безопасен для
// конкурентного использования.
type Cipher struct {
	aead cipher.AEAD
}

// New возвращает Cipher с ключом key (32 байта).
func New(key []byte) (*Cipher, error) {
	if len(key) != KeySize {
		return nil, ErrKeySize
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("crypto: %w", err)
	}
	return &Cipher{aead: aead}, nil
}

// FromConfig возвращает Cipher с ключом crypto.master_key (base64,
// 32 байта). Пустой ключ — ошибка: процесс, которому нужно шифрование,
// не должен подниматься без него.
func FromConfig(cfg config.Crypto) (*Cipher, error) {
	if cfg.MasterKey.Reveal() == "" {
		return nil, errors.New("crypto.master_key: обязательное значение")
	}
	key, err := base64.StdEncoding.DecodeString(cfg.MasterKey.Reveal())
	if err != nil {
		// Текст ошибки декодера содержит позицию, но не значение.
		return nil, fmt.Errorf("crypto.master_key: не base64: %w", err)
	}
	c, err := New(key)
	if err != nil {
		return nil, fmt.Errorf("crypto.master_key: %w", err)
	}
	return c, nil
}

// Seal шифрует plaintext. aad — связанные данные: они не шифруются, но
// входят в проверку целостности. Шифротекст, перенесённый в другую строку
// (другой aad), не расшифруется. Формат: версия (1 байт) | nonce
// (12 байт) | шифротекст с тегом.
func (c *Cipher) Seal(plaintext, aad []byte) ([]byte, error) {
	ns := c.aead.NonceSize()
	out := make([]byte, 1+ns, 1+ns+len(plaintext)+c.aead.Overhead())
	out[0] = formatV1
	if _, err := rand.Read(out[1 : 1+ns]); err != nil {
		return nil, fmt.Errorf("crypto: nonce: %w", err)
	}
	// #nosec G407 -- nonce не постоянный: строкой выше он заполнен crypto/rand.
	return c.aead.Seal(out, out[1:1+ns], plaintext, aad), nil
}

// Open расшифровывает результат Seal с теми же связанными данными.
func (c *Cipher) Open(sealed, aad []byte) ([]byte, error) {
	ns := c.aead.NonceSize()
	if len(sealed) < 1+ns+c.aead.Overhead() || sealed[0] != formatV1 {
		return nil, ErrDecrypt
	}
	plain, err := c.aead.Open(nil, sealed[1:1+ns], sealed[1+ns:], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}
