// Package baokeys — хранилище обёрнутых ключей организаций
// (crypto.KeyStore) в OpenBao (R2.1.4; G5-19: ключи вне копируемой базы,
// выбор хранилища — R1.5.4). Ключ организации по-прежнему обёрнут
// мастер-ключом (crypto.TenantKeys): OpenBao хранит то же, что строка
// platform.tenant_keys, — версию, обёрнутый ключ и отпечаток
// мастер-ключа.
//
// Раскладка в хранилище kv версии 2 (openbao.keys_mount):
//
//	<tenant_id>/v<версия>   wrapped (base64), kek_id — версия ключа
//	<tenant_id>/destroying  audit_id — пометка начатого уничтожения
//
// Каждая версия — отдельный секрет, записанный один раз (check-and-set
// = 0): политика роли приложения даёт на версии create и read без
// update, и записанную версию не перезаписать даже с токеном
// приложения. Уничтожение — удаление метаданных секрета: все его версии
// kv стираются безвозвратно (в снимках OpenBao ключ остаётся до их
// удаления — как в копиях базы; после восстановления снимка уничтожение
// повторяется по журналу, alveola data replay-deletions).
//
// Изоляция организаций — путём: идентификатор организации — первый
// сегмент пути, а обёрнутый ключ связан с организацией и версией (AAD
// обёртки, crypto.TenantKeys), и ключ, переложенный под другую
// организацию, не разворачивается.
//
// Чтение всегда видит предыдущую запись только потому, что ведомые узлы не
// обслуживают чтения сами (disable_standby_reads, deploy/staging/openbao.yaml):
// на этом держатся чтение сразу после создания ключа, ротация и немедленное
// действие уничтожения. Клиент заголовков согласованности не шлёт: индекс записи
// знает только записавший процесс, а другим репликам приложения нужно видеть
// уничтожение тоже.
//
// Ключи, созданные до переключения на OpenBao, лежат в
// platform.tenant_keys (legacy): чтение, не нашедшее версии в OpenBao,
// ищет её там, пока alveola data migrate-keys их не перенесёт.
package baokeys

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"alveola/internal/platform/crypto"
	"alveola/internal/platform/openbao"
)

// markerName — секрет пометки уничтожения в каталоге организации.
const markerName = "destroying"

// Store — ключи организаций в OpenBao.
type Store struct {
	kv     *openbao.KV
	legacy crypto.KeyStore
}

var _ crypto.KeyStore = (*Store)(nil)

// New — хранилище над kv; legacy — прежнее хранилище для ключей, ещё не
// перенесённых (nil — его нет).
func New(kv *openbao.KV, legacy crypto.KeyStore) *Store {
	return &Store{kv: kv, legacy: legacy}
}

func versionPath(tenantID uuid.UUID, version int32) string {
	return tenantID.String() + "/v" + strconv.FormatInt(int64(version), 10)
}

// Versions — номера версий ключа организации в OpenBao по возрастанию.
func (s *Store) Versions(ctx context.Context, tenantID uuid.UUID) ([]int32, error) {
	names, err := s.kv.List(ctx, tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("baokeys: версии ключа %s: %w", tenantID, err)
	}
	var out []int32
	for _, n := range names {
		digits, ok := strings.CutPrefix(n, "v")
		if !ok {
			continue
		}
		v, err := strconv.ParseInt(digits, 10, 32)
		if err != nil || v < 1 {
			continue
		}
		out = append(out, int32(v))
	}
	slices.Sort(out)
	return out, nil
}

// Latest — crypto.KeyStore. При прежнем хранилище — старшая из версий
// обоих: перенос, прерванный на середине, оставляет старшие версии в
// базе, и новая версия, посчитанная только по OpenBao, совпала бы номером
// с перенесённой позже.
func (s *Store) Latest(ctx context.Context, tenantID uuid.UUID) (crypto.WrappedKey, bool, error) {
	vs, err := s.Versions(ctx, tenantID)
	if err != nil {
		return crypto.WrappedKey{}, false, err
	}
	var (
		latest crypto.WrappedKey
		ok     bool
	)
	if len(vs) > 0 {
		if latest, ok, err = s.Version(ctx, tenantID, vs[len(vs)-1]); err != nil {
			return crypto.WrappedKey{}, false, err
		}
	}
	if s.legacy != nil {
		old, oldOK, err := s.legacy.Latest(ctx, tenantID)
		if err != nil {
			return crypto.WrappedKey{}, false, err
		}
		if oldOK && (!ok || old.Version > latest.Version) {
			return old, true, nil
		}
	}
	return latest, ok, nil
}

// Version — crypto.KeyStore.
func (s *Store) Version(ctx context.Context, tenantID uuid.UUID, version int32) (crypto.WrappedKey, bool, error) {
	data, err := s.kv.Get(ctx, versionPath(tenantID, version))
	switch {
	case errors.Is(err, openbao.ErrNotFound):
		if s.legacy == nil {
			return crypto.WrappedKey{}, false, nil
		}
		return s.legacy.Version(ctx, tenantID, version)
	case err != nil:
		return crypto.WrappedKey{}, false, fmt.Errorf("baokeys: ключ %s версии %d: %w", tenantID, version, err)
	}
	wrapped, err := base64.StdEncoding.DecodeString(data["wrapped"])
	if err != nil || len(wrapped) == 0 || data["kek_id"] == "" {
		return crypto.WrappedKey{}, false, fmt.Errorf("baokeys: ключ %s версии %d: повреждённая запись", tenantID, version)
	}
	return crypto.WrappedKey{Version: version, Wrapped: wrapped, KEKID: data["kek_id"]}, true, nil
}

// Insert — crypto.KeyStore: версия записывается, только если её ещё нет.
func (s *Store) Insert(ctx context.Context, tenantID uuid.UUID, k crypto.WrappedKey) (bool, error) {
	err := s.kv.Create(ctx, versionPath(tenantID, k.Version), map[string]string{
		"wrapped": base64.StdEncoding.EncodeToString(k.Wrapped),
		"kek_id":  k.KEKID,
	})
	switch {
	case errors.Is(err, openbao.ErrCASMismatch):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("baokeys: запись ключа %s версии %d: %w", tenantID, k.Version, err)
	}
	return true, nil
}

// Destruction — идентификатор записи журнала аудита начатого уничтожения
// ключей организации: пометка уже есть — её идентификатор, нет —
// записывается id. Запись журнала с этим идентификатором вставляется
// один раз (admin/adapter/repo.AuditRepo.AppendTxOnce), и повтор
// уничтожения после сбоя между записью журнала и стиранием ключей не
// плодит записей.
func (s *Store) Destruction(ctx context.Context, tenantID, id uuid.UUID) (uuid.UUID, error) {
	path := tenantID.String() + "/" + markerName
	err := s.kv.Create(ctx, path, map[string]string{"audit_id": id.String()})
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, openbao.ErrCASMismatch) {
		return uuid.Nil, fmt.Errorf("baokeys: пометка уничтожения %s: %w", tenantID, err)
	}
	data, err := s.kv.Get(ctx, path)
	if err != nil {
		return uuid.Nil, fmt.Errorf("baokeys: пометка уничтожения %s: %w", tenantID, err)
	}
	existing, err := uuid.Parse(data["audit_id"])
	if err != nil {
		return uuid.Nil, fmt.Errorf("baokeys: пометка уничтожения %s: повреждённая запись", tenantID)
	}
	return existing, nil
}

// Destroy безвозвратно стирает все версии ключа организации, затем
// пометку уничтожения; ключей нет — не ошибка.
func (s *Store) Destroy(ctx context.Context, tenantID uuid.UUID) error {
	vs, err := s.Versions(ctx, tenantID)
	if err != nil {
		return err
	}
	for _, v := range vs {
		if err := s.kv.Destroy(ctx, versionPath(tenantID, v)); err != nil {
			return fmt.Errorf("baokeys: уничтожение ключа %s версии %d: %w", tenantID, v, err)
		}
	}
	if err := s.kv.Destroy(ctx, tenantID.String()+"/"+markerName); err != nil {
		return fmt.Errorf("baokeys: пометка уничтожения %s: %w", tenantID, err)
	}
	return nil
}
