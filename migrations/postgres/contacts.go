package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"alveola/internal/platform/crypto"
)

// Option — параметр запуска миграций.
type Option func(*options)

type options struct {
	masterKey, hmacKey []byte
}

// WithFieldKeys — мастер-ключ (crypto.master_key) и ключ имитовставки
// (crypto.hmac_key) для миграций, переносящих персональные данные
// организаций в шифротекст (0100803, R0.10.8). Без них такая миграция
// выполняется, только если переносить нечего (новая база).
func WithFieldKeys(masterKey, hmacKey []byte) Option {
	return func(o *options) { o.masterKey, o.hmacKey = masterKey, hmacKey }
}

// Метки полей адреса учётной записи (crypto.Field). Совпадают с метками
// модулей (internal/tenant/app/tenants.AccountEmailLabel,
// internal/identity/app/profiles.EmailLabel) и фикстуры testkit: модуль
// обязан открыть шифротекст, записанный миграцией. Пакет миграций модули
// не импортирует (миграции — не часть модуля), поэтому метки повторены, а
// совпадение проверяет TestRun_AccountEmailsSealed.
const (
	accountEmailLabel = "alveola.account-email.v1"
	profileEmailLabel = "alveola.profile-email.v1"
)

// contactMigrations — Go-миграции переноса адресов (R0.10.8). Отдельно от
// реестра goMigrations (river.go): тому не нужны параметры запуска, а
// проверка шага 6 допускает в river.go только добавленные строки.
func contactMigrations(o options) []goMigration {
	return []goMigration{{
		name: "0100803_tenants_account_email_backfill.go",
		migration: goose.NewGoMigration(100803,
			&goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error { return sealAccountEmails(ctx, tx, o) }},
			// Откат шифротекста не трогает: открытые колонки на месте до
			// 0100804, и код до R0.10.8 читает их.
			&goose.GoFunc{RunTx: func(context.Context, *sql.Tx) error { return nil }},
		),
	}}
}

// rlsTables — таблицы, которые миграция читает и пишет. Миграцию
// выполняет владелец схем, а таблицы под FORCE ROW LEVEL SECURITY
// подчиняют политикам и владельца, у которого политик нет: на время
// миграции FORCE снимается и восстанавливается в той же транзакции —
// другие сеансы промежуточного состояния не видят (DDL транзакционен), а
// набор изоляции проверяет FORCE каждой таблицы по каталогу (шаг 5).
var rlsTables = []string{"tenants.users", "tenants.invitations", "profiles.profiles", "platform.tenant_keys"}

// sealAccountEmails — шаг «перенос данных» (11-cicd-and-environments.md,
// раздел 3.1; FR-28c): каждый открытый адрес участника, приглашения и
// профиля шифруется ключом организации (версия 1 ключа создаётся, если
// её ещё нет), у участника и приглашения — ещё имитовставка. Строки с
// уже заполненным шифротекстом пропускаются: повторный запуск безопасен.
func sealAccountEmails(ctx context.Context, tx *sql.Tx, o options) error {
	for _, t := range rlsTables {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+t+` NO FORCE ROW LEVEL SECURITY`); err != nil {
			return err
		}
	}
	var pending int
	if err := tx.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM tenants.users WHERE email IS NOT NULL AND email_ciphertext IS NULL)
		     + (SELECT count(*) FROM tenants.invitations WHERE email IS NOT NULL AND email_ciphertext IS NULL)
		     + (SELECT count(*) FROM profiles.profiles WHERE email IS NOT NULL AND email_ciphertext IS NULL)`).
		Scan(&pending); err != nil {
		return err
	}
	if pending > 0 {
		if len(o.masterKey) == 0 || len(o.hmacKey) == 0 {
			return fmt.Errorf("адресов открытым текстом: %d; для переноса в шифротекст нужны crypto.master_key и crypto.hmac_key "+
				"(переменные ALVEOLA_CRYPTO__MASTER_KEY, ALVEOLA_CRYPTO__HMAC_KEY задачи миграций)", pending)
		}
		keys, err := crypto.NewTenantKeys(o.masterKey, txKeys{tx: tx})
		if err != nil {
			return fmt.Errorf("crypto.master_key: %w", err)
		}
		mac, err := crypto.NewMAC(o.hmacKey)
		if err != nil {
			return fmt.Errorf("crypto.hmac_key: %w", err)
		}
		account := crypto.NewField(keys, mac, accountEmailLabel)
		profile := crypto.NewField(keys, mac, profileEmailLabel)
		for _, s := range []struct {
			table, id string
			field     *crypto.Field
			lookup    bool
		}{
			{"tenants.users", "user_id", account, true},
			{"tenants.invitations", "invitation_id", account, true},
			{"profiles.profiles", "user_id", profile, false},
		} {
			if err := sealTable(ctx, tx, s.table, s.id, s.field, s.lookup); err != nil {
				return fmt.Errorf("%s: %w", s.table, err)
			}
		}
	}
	for _, t := range rlsTables {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+t+` FORCE ROW LEVEL SECURITY`); err != nil {
			return err
		}
	}
	return nil
}

// sealTable шифрует открытые адреса таблицы table (ключ строки — колонка
// id). Имена таблиц и колонок — константы миграции, значения — параметры.
func sealTable(ctx context.Context, tx *sql.Tx, table, id string, f *crypto.Field, lookup bool) error {
	list, err := plaintextRows(ctx, tx, table, id)
	if err != nil {
		return err
	}
	for _, r := range list {
		sealed, err := f.Seal(ctx, r.tenant, r.id, r.email)
		if err != nil {
			return err
		}
		set, args := `email_ciphertext = $2`, []any{r.id, sealed}
		if lookup {
			mac, err := f.Lookup(r.tenant, r.email)
			if err != nil {
				return err
			}
			set, args = `email_ciphertext = $2, email_hmac = $3`, append(args, mac)
		}
		// #nosec G202 -- имена таблицы и колонок — константы миграции, значения — параметры
		query := `UPDATE ` + table + ` SET ` + set + ` WHERE ` + id + ` = $1`
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

// plaintextRow — строка с открытым адресом.
type plaintextRow struct {
	id, tenant uuid.UUID
	email      string
}

// plaintextRows читает строки table с открытым адресом без шифротекста
// целиком до обновлений: в одном соединении нельзя держать открытый курсор
// и выполнять запросы.
func plaintextRows(ctx context.Context, tx *sql.Tx, table, id string) (list []plaintextRow, err error) {
	// #nosec G202 -- имена таблицы и колонки — константы миграции
	query := `SELECT ` + id + `, tenant_id, email FROM ` + table + ` WHERE email IS NOT NULL AND email_ciphertext IS NULL`
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var r plaintextRow
		if err := rows.Scan(&r.id, &r.tenant, &r.email); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// txKeys — хранилище ключей организаций (crypto.KeyStore) в транзакции
// миграции: те же запросы, что pgkeys.Store, но с организацией в
// аргументах — у владельца схем нет контекста организации, а FORCE с
// platform.tenant_keys на время миграции снят.
type txKeys struct{ tx *sql.Tx }

var _ crypto.KeyStore = txKeys{}

func (s txKeys) Latest(ctx context.Context, tenantID uuid.UUID) (crypto.WrappedKey, bool, error) {
	return s.one(ctx, `SELECT version, wrapped_key, kek_id FROM platform.tenant_keys
		WHERE tenant_id = $1 ORDER BY version DESC LIMIT 1`, tenantID)
}

func (s txKeys) Version(ctx context.Context, tenantID uuid.UUID, version int32) (crypto.WrappedKey, bool, error) {
	return s.one(ctx, `SELECT version, wrapped_key, kek_id FROM platform.tenant_keys
		WHERE tenant_id = $1 AND version = $2`, tenantID, version)
}

func (s txKeys) Insert(ctx context.Context, tenantID uuid.UUID, k crypto.WrappedKey) (bool, error) {
	res, err := s.tx.ExecContext(ctx, `
		INSERT INTO platform.tenant_keys (tenant_id, version, wrapped_key, kek_id)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, version) DO NOTHING`, tenantID, k.Version, k.Wrapped, k.KEKID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s txKeys) one(ctx context.Context, query string, args ...any) (crypto.WrappedKey, bool, error) {
	var k crypto.WrappedKey
	err := s.tx.QueryRowContext(ctx, query, args...).Scan(&k.Version, &k.Wrapped, &k.KEKID)
	if errors.Is(err, sql.ErrNoRows) {
		return crypto.WrappedKey{}, false, nil
	}
	return k, err == nil, err
}

// migrationName — имя миграции для вывода: Go-миграции переноса адресов,
// затем общий порядок sourceName (river.go).
func migrationName(s *goose.Source) string {
	for _, g := range contactMigrations(options{}) {
		if g.migration.Version == s.Version {
			return g.name
		}
	}
	return sourceName(s)
}
