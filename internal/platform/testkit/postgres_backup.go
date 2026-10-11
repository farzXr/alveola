package testkit

import (
	"context"
	"fmt"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"
)

// BackupPostgres снимает «резервную копию» базы db для учения
// восстановления (R1.5.4, FR-47a): копия — база-клон CREATE DATABASE …
// TEMPLATE; сеансы с db перед этим разрываются (клон шаблона с сеансами
// невозможен), поэтому приложение теста на время копии останавливается.
// Возвращает восстановление: db удаляется и создаётся заново из копии —
// с теми же правами на базу, что у PostgresDatabase (их шаблон не
// копирует). Копия удаляется по завершении теста.
func BackupPostgres(t testing.TB, db PostgresDB) (restore func()) {
	t.Helper()
	backup := db.Name + "_backup"
	clone := func(target, source string) {
		t.Helper()
		ctx := context.Background()
		conn := adminConn(t, db)
		defer func() {
			if err := conn.Close(ctx); err != nil {
				t.Errorf("testkit: закрытие соединения: %v", err)
			}
		}()
		stmts := []string{
			fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", pgx.Identifier{target}.Sanitize()),
			fmt.Sprintf("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s' AND pid <> pg_backend_pid()", source),
			fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s OWNER %s", pgx.Identifier{target}.Sanitize(),
				pgx.Identifier{source}.Sanitize(), pgx.Identifier{pgOwnerUser}.Sanitize()),
			fmt.Sprintf("REVOKE ALL ON DATABASE %s FROM PUBLIC", pgx.Identifier{target}.Sanitize()),
			fmt.Sprintf("GRANT CONNECT, TEMPORARY ON DATABASE %s TO %s", pgx.Identifier{target}.Sanitize(),
				pgx.Identifier{pgAppUser}.Sanitize()),
		}
		for _, q := range stmts {
			if _, err := conn.Exec(ctx, q); err != nil {
				t.Fatalf("testkit: %s: %v", q, err)
			}
		}
	}
	clone(backup, db.Name)
	t.Cleanup(func() {
		conn := adminConn(t, db)
		defer conn.Close(context.Background()) //nolint:errcheck // уборка теста
		if _, err := conn.Exec(context.Background(),
			fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", pgx.Identifier{backup}.Sanitize())); err != nil {
			t.Errorf("testkit: удаление копии %s: %v", backup, err)
		}
	})
	return func() {
		t.Helper()
		clone(db.Name, backup)
	}
}

// adminConn — соединение суперпользователя с базой postgres сервера db.
func adminConn(t testing.TB, db PostgresDB) *pgx.Conn {
	t.Helper()
	u, err := url.Parse(db.AdminDSN)
	if err != nil {
		t.Fatalf("testkit: адрес базы: %v", err)
	}
	u.Path = "/postgres"
	conn, err := pgx.Connect(context.Background(), u.String())
	if err != nil {
		t.Fatalf("testkit: соединение с postgres: %v", err)
	}
	return conn
}
