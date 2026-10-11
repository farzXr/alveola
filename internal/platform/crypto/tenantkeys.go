package crypto

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"

	"alveola/internal/platform/config"
)

// Ключи организаций — конвертное шифрование (envelope encryption) полей с
// персональными данными организации: адресов контактных каналов
// (06-data-contracts.md, раздел 4.1, address_ciphertext; FR-28c, R0.8.1),
// далее — персональных данных журнала аудита (R1.4.2).
//
// Иерархия ключей:
//
//	мастер-ключ платформы (crypto.master_key, KEK; Secret Kubernetes,
//	с R2 — ключ Transit в OpenBao)
//	  └─ ключ организации (DEK, AES-256, случайный), версии 1, 2, …;
//	     хранится ТОЛЬКО обёрнутым мастер-ключом (KeyStore:
//	     platform.tenant_keys)
//	       └─ шифротекст поля: формат 2, номер версии ключа в заголовке
//
// Зачем ключ на организацию (FR-47a, US-707, R1.5.4): удаление данных
// организации уничтожает её ключ, и все её шифротексты — в базе, в
// репликах, в выгрузках — становятся нечитаемыми без перешифрования и
// без поиска копий. Один ключ платформы этого не позволяет: уничтожить
// его — уничтожить данные всех организаций.
//
// Ротация ключа организации — новая версия (Rotate): новые значения
// шифруются ею, прежние читаются своей версией, номер которой записан в
// шифротексте. Перешифровывать сохранённое не нужно. Ротация
// мастер-ключа перешифровывает только обёрнутые ключи организаций (строк
// по числу организаций и версий), а не данные; отпечаток мастер-ключа
// (KEKID) у каждой строки показывает, какие из них ещё обёрнуты прежним.

// formatTenant — первый байт шифротекста ключом организации: формат 2.
// Затем — версия ключа организации (4 байта, big-endian) и шифротекст
// формата 1 ключом этой версии (Cipher.Seal). Шифротекст формата 1
// (ключ платформы) этим методом не открывается, и наоборот: Open
// различает их по первому байту.
const formatTenant byte = 2

// tenantHeader — длина заголовка формата 2: байт формата и версия.
const tenantHeader = 1 + 4

// Ошибки ключей организаций.
var (
	// ErrKeyUnavailable — ключа нужной версии нет: он не создавался либо
	// уничтожен вместе с данными организации (FR-47a). Шифротекст такого
	// ключа не читается ничем и никогда — это и есть результат удаления.
	ErrKeyUnavailable = errors.New("crypto: ключ организации уничтожен или не существует")
	// ErrForeignKEK — ключ организации обёрнут другим мастер-ключом:
	// процесс запущен не с тем crypto.master_key, либо ротация мастер-ключа
	// не завершена.
	ErrForeignKEK = errors.New("crypto: ключ организации обёрнут другим мастер-ключом")
)

// WrappedKey — версия ключа организации в хранилище: сам ключ только в
// зашифрованном мастер-ключом виде.
type WrappedKey struct {
	// Version — номер версии, с 1.
	Version int32
	// Wrapped — ключ организации, зашифрованный мастер-ключом (Cipher.Seal
	// с AAD «организация и версия»: строку нельзя перенести к другой
	// организации или выдать за другую версию).
	Wrapped []byte
	// KEKID — отпечаток мастер-ключа, которым обёрнут ключ.
	KEKID string
}

// KeyStore — хранилище обёрнутых ключей организаций. Реализация R0–R1 —
// таблица platform.tenant_keys (pgkeys.Store), с R2 — OpenBao. Методы
// выполняются в собственной транзакции: вызывающий не держит открытую
// транзакцию на время обращения к хранилищу.
type KeyStore interface {
	// Latest — последняя версия ключа организации; ok = false — ключа ещё
	// нет.
	Latest(ctx context.Context, tenantID uuid.UUID) (k WrappedKey, ok bool, err error)
	// Version — версия version; ok = false — её нет (не создавалась или
	// уничтожена).
	Version(ctx context.Context, tenantID uuid.UUID, version int32) (k WrappedKey, ok bool, err error)
	// Insert сохраняет новую версию; created = false — такая версия уже
	// есть (её одновременно создал другой процесс).
	Insert(ctx context.Context, tenantID uuid.UUID, k WrappedKey) (created bool, err error)
}

// TenantKeys — шифрование полей ключом организации. Ключи организаций
// в памяти не кэшируются: каждое обращение читает обёрнутый ключ из
// хранилища (одна строка по первичному ключу) — уничтожение ключа
// (R1.5.4) действует немедленно во всех репликах. Безопасен для
// конкурентного использования.
type TenantKeys struct {
	kek   *Cipher
	kekID string
	store KeyStore
}

// NewTenantKeys — ключи организаций под мастер-ключом master (32 байта).
func NewTenantKeys(master []byte, store KeyStore) (*TenantKeys, error) {
	kek, err := New(master)
	if err != nil {
		return nil, err
	}
	return &TenantKeys{kek: kek, kekID: KEKID(master), store: store}, nil
}

// TenantKeysFromConfig — ключи организаций под мастер-ключом
// crypto.master_key.
func TenantKeysFromConfig(cfg config.Crypto, store KeyStore) (*TenantKeys, error) {
	if cfg.MasterKey.Reveal() == "" {
		return nil, errors.New("crypto.master_key: обязательное значение")
	}
	master, err := base64.StdEncoding.DecodeString(cfg.MasterKey.Reveal())
	if err != nil {
		return nil, fmt.Errorf("crypto.master_key: не base64: %w", err)
	}
	k, err := NewTenantKeys(master, store)
	if err != nil {
		return nil, fmt.Errorf("crypto.master_key: %w", err)
	}
	return k, nil
}

// KEKID — отпечаток мастер-ключа: первые 8 байт SHA-256 от метки и ключа
// в шестнадцатеричной записи. По отпечатку ключ не восстанавливается, а
// строки, обёрнутые прежним мастер-ключом, отличимы от обёрнутых
// действующим.
func KEKID(master []byte) string {
	h := sha256.New()
	h.Write([]byte("alveola.kek-id.v1|")) //nolint:errcheck // запись в hash.Hash ошибки не возвращает
	h.Write(master)                       //nolint:errcheck // запись в hash.Hash ошибки не возвращает
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// Seal шифрует plaintext действующей версией ключа организации tenantID;
// ключа нет — создаёт версию 1. aad — связанные данные вызывающего (метка
// поля и идентификатор строки): организация добавляется к ним всегда, и
// шифротекст, перенесённый в строку другой организации, не открывается
// даже при совпавших aad.
func (t *TenantKeys) Seal(ctx context.Context, tenantID uuid.UUID, plaintext, aad []byte) ([]byte, error) {
	k, err := t.current(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	dek, err := t.unwrap(tenantID, k)
	if err != nil {
		return nil, err
	}
	inner, err := dek.Seal(plaintext, dataAAD(tenantID, aad))
	if err != nil {
		return nil, err
	}
	out := make([]byte, tenantHeader, tenantHeader+len(inner))
	out[0] = formatTenant
	binary.BigEndian.PutUint32(out[1:tenantHeader], uint32(k.Version)) // #nosec G115 -- версия положительна, проверено в current
	return append(out, inner...), nil
}

// Open расшифровывает результат Seal с теми же tenantID и aad. Версия
// ключа — из заголовка шифротекста. Ключа этой версии нет —
// ErrKeyUnavailable; шифротекст повреждён, другого формата, другой
// организации или с другими aad — ErrDecrypt.
func (t *TenantKeys) Open(ctx context.Context, tenantID uuid.UUID, sealed, aad []byte) ([]byte, error) {
	if len(sealed) < tenantHeader || sealed[0] != formatTenant {
		return nil, ErrDecrypt
	}
	version := binary.BigEndian.Uint32(sealed[1:tenantHeader])
	if version == 0 || version > 1<<31-1 {
		return nil, ErrDecrypt
	}
	k, ok, err := t.store.Version(ctx, tenantID, int32(version)) // #nosec G115 -- диапазон проверен выше
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrKeyUnavailable
	}
	dek, err := t.unwrap(tenantID, k)
	if err != nil {
		return nil, err
	}
	return dek.Open(sealed[tenantHeader:], dataAAD(tenantID, aad))
}

// Rotate создаёт следующую версию ключа организации и возвращает её номер:
// с этого момента Seal шифрует ею, а значения прежних версий читаются как
// раньше. Перешифровка сохранённого не требуется.
func (t *TenantKeys) Rotate(ctx context.Context, tenantID uuid.UUID) (int32, error) {
	k, ok, err := t.store.Latest(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	next := int32(1)
	if ok {
		next = k.Version + 1
	}
	created, err := t.create(ctx, tenantID, next)
	if err != nil {
		return 0, err
	}
	if !created {
		return 0, fmt.Errorf("crypto: версия %d ключа организации уже создана другим процессом", next)
	}
	return next, nil
}

// current — действующая версия ключа организации; ключа нет — создаётся
// версия 1. Одновременное создание двумя процессами безопасно: вставка
// второго не проходит (первичный ключ), и оба читают версию первого.
func (t *TenantKeys) current(ctx context.Context, tenantID uuid.UUID) (WrappedKey, error) {
	k, ok, err := t.store.Latest(ctx, tenantID)
	if err != nil {
		return WrappedKey{}, err
	}
	if !ok {
		if _, err := t.create(ctx, tenantID, 1); err != nil {
			return WrappedKey{}, err
		}
		if k, ok, err = t.store.Latest(ctx, tenantID); err != nil {
			return WrappedKey{}, err
		}
		if !ok {
			return WrappedKey{}, ErrKeyUnavailable
		}
	}
	if k.Version < 1 {
		return WrappedKey{}, ErrDecrypt
	}
	return k, nil
}

// create порождает случайный ключ версии version, оборачивает его
// мастер-ключом и сохраняет.
func (t *TenantKeys) create(ctx context.Context, tenantID uuid.UUID, version int32) (bool, error) {
	dek := make([]byte, KeySize)
	if _, err := rand.Read(dek); err != nil {
		return false, fmt.Errorf("crypto: ключ организации: %w", err)
	}
	wrapped, err := t.kek.Seal(dek, wrapAAD(tenantID, version))
	if err != nil {
		return false, err
	}
	return t.store.Insert(ctx, tenantID, WrappedKey{Version: version, Wrapped: wrapped, KEKID: t.kekID})
}

// unwrap — ключ организации из обёрнутого.
func (t *TenantKeys) unwrap(tenantID uuid.UUID, k WrappedKey) (*Cipher, error) {
	if k.KEKID != t.kekID {
		return nil, ErrForeignKEK
	}
	dek, err := t.kek.Open(k.Wrapped, wrapAAD(tenantID, k.Version))
	if err != nil {
		return nil, err
	}
	return New(dek)
}

// wrapAAD — связанные данные обёртки ключа: организация и версия.
func wrapAAD(tenantID uuid.UUID, version int32) []byte {
	return []byte("alveola.tenant-key.v1|" + tenantID.String() + "|" + strconv.Itoa(int(version)))
}

// dataAAD — связанные данные шифротекста поля: организация и связанные
// данные вызывающего.
func dataAAD(tenantID uuid.UUID, aad []byte) []byte {
	out := []byte("alveola.tenant-data.v1|" + tenantID.String() + "|")
	return append(out, aad...)
}
