package crypto

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

// ErrFieldUnavailable — поле нельзя зашифровать или найти: процесс
// собран без ключей (служебная подкоманда, которой поле не нужно).
var ErrFieldUnavailable = errors.New("crypto: ключи поля персональных данных не заданы (crypto.master_key, crypto.hmac_key)")

// Field — поле персональных данных организации в колонке (FR-28c;
// 00-conventions.md, раздел 10.3): значение хранится шифротекстом ключом
// организации (TenantKeys), поиск по нему — по имитовставке с ключом
// платформы (MAC), а не по открытому значению и не по простому хешу.
//
// Метка Label разделяет области: она входит и в связанные данные
// шифротекста (вместе с идентификатором строки — шифротекст нельзя
// перенести в другую строку или колонку), и в сообщение имитовставки
// (вместе с организацией — одинаковые значения в разных организациях
// дают разные имитовставки, и по копии базы нельзя сопоставить одного
// человека в двух организациях).
//
// Шифрование и расшифровка обращаются к хранилищу ключей в собственной
// транзакции (TenantKeys): Seal — до транзакции модуля, Open — после
// неё. Имитовставка ключей хранилища не требует.
type Field struct {
	keys  *TenantKeys
	mac   *MAC
	label string
}

// NewField — поле с меткой label. keys и mac могут быть nil (процесс без
// ключей): тогда операции поля возвращают ErrFieldUnavailable.
func NewField(keys *TenantKeys, mac *MAC, label string) *Field {
	return &Field{keys: keys, mac: mac, label: label}
}

// Seal шифрует значение value строки rowID организации tenantID.
func (f *Field) Seal(ctx context.Context, tenantID, rowID uuid.UUID, value string) ([]byte, error) {
	if f == nil || f.keys == nil {
		return nil, ErrFieldUnavailable
	}
	return f.keys.Seal(ctx, tenantID, []byte(value), f.aad(rowID))
}

// Open расшифровывает значение строки rowID, зашифрованное Seal.
func (f *Field) Open(ctx context.Context, tenantID, rowID uuid.UUID, sealed []byte) (string, error) {
	if f == nil || f.keys == nil {
		return "", ErrFieldUnavailable
	}
	b, err := f.keys.Open(ctx, tenantID, sealed, f.aad(rowID))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Lookup — имитовставка значения value в организации tenantID: ключ
// поиска и уникальности вместо открытого значения. Значение
// нормализуется вызывающим (адрес почты — в нижнем регистре) до вызова:
// имитовставки разных записей одного значения иначе не совпадут.
func (f *Field) Lookup(tenantID uuid.UUID, value string) ([]byte, error) {
	if f == nil || f.mac == nil {
		return nil, ErrFieldUnavailable
	}
	return f.mac.Sum([]byte(f.label + "|" + tenantID.String() + "|" + value)), nil
}

// Equal сравнивает имитовставки за время, не зависящее от их содержимого.
func (f *Field) Equal(a, b []byte) bool { return len(a) > 0 && f.mac != nil && f.mac.Equal(a, b) }

func (f *Field) aad(rowID uuid.UUID) []byte { return []byte(f.label + "|" + rowID.String()) }
