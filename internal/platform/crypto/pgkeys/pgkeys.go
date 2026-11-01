// Package pgkeys — хранилище обёрнутых ключей организаций
// (crypto.KeyStore) в таблице platform.tenant_keys PostgreSQL (R0.8.1).
// Отдельный пакет, а не часть crypto: crypto не зависит от platform/pg, и
// фикстуры testkit (их импортируют тесты pg) пользуются им без цикла
// импорта.
package pgkeys

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/crypto"
	"alveola/internal/platform/pg"
)

// Store — обёрнутые ключи организаций в таблице platform.tenant_keys
// (0080101_platform_tenant_keys.sql). Таблица под RLS: каждое обращение —
// транзакция с контекстом своей организации (InTenantTx); предикат по
// организации стоит и в самом запросе — второй барьер на случай
// миграции, снявшей RLS (мутации набора изоляции, make mutate-isolation).
//
// Рабочей роли разрешены только чтение и вставка: изменить или удалить
// ключ приложение не может. Уничтожение ключа при удалении данных
// организации (FR-47a) — отдельная операция с записью в журнал аудита
// (R1.5.4): Destroy в транзакции роли alveola_key_shredder.
type Store struct {
	pool *pg.Pool
}

var _ crypto.KeyStore = (*Store)(nil)

// New — хранилище над пулом приложения.
func New(pool *pg.Pool) *Store { return &Store{pool: pool} }

// Latest — последняя версия ключа организации.
func (s *Store) Latest(ctx context.Context, tenantID uuid.UUID) (crypto.WrappedKey, bool, error) {
	return s.one(ctx, tenantID, `
		SELECT version, wrapped_key, kek_id FROM platform.tenant_keys
		WHERE tenant_id = $1
		ORDER BY version DESC LIMIT 1`, tenantID)
}

// Version — версия version ключа организации.
func (s *Store) Version(ctx context.Context, tenantID uuid.UUID, version int32) (crypto.WrappedKey, bool, error) {
	return s.one(ctx, tenantID, `
		SELECT version, wrapped_key, kek_id FROM platform.tenant_keys
		WHERE tenant_id = $1 AND version = $2`, tenantID, version)
}

// All — все версии ключа организации по возрастанию: перенос ключей в
// OpenBao (R2.1.4, alveola data migrate-keys).
func (s *Store) All(ctx context.Context, tenantID uuid.UUID) ([]crypto.WrappedKey, error) {
	var out []crypto.WrappedKey
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT version, wrapped_key, kek_id FROM platform.tenant_keys
			WHERE tenant_id = $1 ORDER BY version`, tenantID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (crypto.WrappedKey, error) {
			var k crypto.WrappedKey
			err := r.Scan(&k.Version, &k.Wrapped, &k.KEKID)
			return k, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("platform.tenant_keys: чтение: %w", err)
	}
	return out, nil
}

// Insert сохраняет версию; существующая версия не перезаписывается.
// Организация строки — из контекста транзакции: политика WITH CHECK
// сверяет её с тем же значением.
func (s *Store) Insert(ctx context.Context, tenantID uuid.UUID, k crypto.WrappedKey) (bool, error) {
	var created bool
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO platform.tenant_keys (tenant_id, version, wrapped_key, kek_id)
			VALUES (NULLIF(current_setting('app.tenant_id', true), '')::uuid, $1, $2, $3)
			ON CONFLICT (tenant_id, version) DO NOTHING`, k.Version, k.Wrapped, k.KEKID)
		if err != nil {
			return err
		}
		created = tag.RowsAffected() == 1
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("platform.tenant_keys: запись: %w", err)
	}
	return created, nil
}

// Destroy удаляет все версии ключа организации из контекста транзакции
// tx и возвращает номера уничтоженных версий (по возрастанию); ключей нет
// — пустой перечень. tx — транзакция роли alveola_key_shredder с
// контекстом организации (pg.InSystemTenantTx, строка И-14): рабочей роли
// удаление ключей не выдано. После уничтожения шифротексты организации
// не расшифровываются нигде — ни в строках, ни в резервных копиях,
// восстановленных после повтора журнала уничтожений (R1.5.4).
func Destroy(ctx context.Context, tx pgx.Tx) ([]int32, error) {
	rows, err := tx.Query(ctx, `
		DELETE FROM platform.tenant_keys
		WHERE tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid
		RETURNING version`)
	if err != nil {
		return nil, fmt.Errorf("platform.tenant_keys: уничтожение: %w", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return nil, fmt.Errorf("platform.tenant_keys: уничтожение: %w", err)
	}
	slices.Sort(versions)
	return versions, nil
}

// Remove удаляет перенесённые в OpenBao версии versions ключа
// организации из контекста транзакции tx (роль alveola_key_shredder, как
// у Destroy; R2.1.4, alveola data migrate-keys). Только перечисленные:
// версия, созданная в базе после чтения переноса, остаётся до следующего
// запуска, а не теряется.
func Remove(ctx context.Context, tx pgx.Tx, versions []int32) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM platform.tenant_keys
		WHERE tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid
		  AND version = ANY($1)`, versions); err != nil {
		return fmt.Errorf("platform.tenant_keys: удаление перенесённых: %w", err)
	}
	return nil
}

func (s *Store) one(ctx context.Context, tenantID uuid.UUID, query string, args ...any) (crypto.WrappedKey, bool, error) {
	var (
		k  crypto.WrappedKey
		ok bool
	)
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, query, args...).Scan(&k.Version, &k.Wrapped, &k.KEKID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		ok = true
		return nil
	})
	if err != nil {
		return crypto.WrappedKey{}, false, fmt.Errorf("platform.tenant_keys: чтение: %w", err)
	}
	return k, ok, nil
}
