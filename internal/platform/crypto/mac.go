package crypto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"

	"alveola/internal/platform/config"
)

// MinMACKeySize — наименьшая длина ключа имитовставки: размер выхода
// SHA-256. Более короткий ключ снижает стойкость HMAC (RFC 2104, раздел 3).
const MinMACKeySize = 32

// MACSize — длина имитовставки HMAC-SHA256 в байтах.
const MACSize = sha256.Size

// ErrMACKeySize — ключ имитовставки короче MinMACKeySize.
var ErrMACKeySize = errors.New("crypto: ключ имитовставки должен быть не короче 32 байт")

// MAC — имитовставка HMAC-SHA256 с ключом платформы crypto.hmac_key
// (00-conventions.md, раздел 5). Хранимое значение секрета с малым
// пространством перебора (код привязки устройства, FR-14b) — имитовставка
// с ключом, а не хеш: простой хеш кода из 10 символов обращается перебором
// по копии базы, имитовставка без ключа — нет. Безопасен для
// конкурентного использования.
type MAC struct {
	key []byte
}

// NewMAC возвращает MAC с ключом key (не короче MinMACKeySize).
func NewMAC(key []byte) (*MAC, error) {
	if len(key) < MinMACKeySize {
		return nil, ErrMACKeySize
	}
	return &MAC{key: append([]byte(nil), key...)}, nil
}

// MACFromConfig возвращает MAC с ключом crypto.hmac_key (base64). Пустой
// ключ — ошибка: процесс, которому нужна имитовставка (привязка
// устройства, загрузка партии), не должен подниматься без него.
func MACFromConfig(cfg config.Crypto) (*MAC, error) {
	if cfg.HMACKey.Reveal() == "" {
		return nil, errors.New("crypto.hmac_key: обязательное значение")
	}
	key, err := base64.StdEncoding.DecodeString(cfg.HMACKey.Reveal())
	if err != nil {
		// Текст ошибки декодера содержит позицию, но не значение.
		return nil, fmt.Errorf("crypto.hmac_key: не base64: %w", err)
	}
	m, err := NewMAC(key)
	if err != nil {
		return nil, fmt.Errorf("crypto.hmac_key: %w", err)
	}
	return m, nil
}

// Sum возвращает имитовставку сообщения msg (MACSize байт). Разделение
// областей применения (код привязки, другие секреты) — забота
// вызывающего: сообщение начинается с метки области, иначе
// имитовставка одной области подошла бы к другой.
func (m *MAC) Sum(msg []byte) []byte {
	h := hmac.New(sha256.New, m.key)
	h.Write(msg) //nolint:errcheck // запись в hash.Hash ошибки не возвращает
	return h.Sum(nil)
}

// Equal сравнивает две имитовставки за время, не зависящее от их
// содержимого (hmac.Equal): обычное сравнение завершается на первом
// несовпадающем байте, и время ответа раскрывает длину совпавшего
// префикса.
func (m *MAC) Equal(a, b []byte) bool { return hmac.Equal(a, b) }
