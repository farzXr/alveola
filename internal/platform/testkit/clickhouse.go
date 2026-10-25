package testkit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/testcontainers/testcontainers-go"
	tcclickhouse "github.com/testcontainers/testcontainers-go/modules/clickhouse"
)

const (
	chUser     = "alveola"
	chPassword = "alveola"
)

// ClickHouseDB — база ClickHouse, выделенная одному тесту. Поля
// повторяют раздел конфигурации ch (00-conventions.md, раздел 5).
type ClickHouseDB struct {
	// Addr — адрес нативного протокола, host:port.
	Addr     string
	Database string
	User     string
	Password string
}

// Options возвращает параметры подключения clickhouse-go к базе теста.
func (db ClickHouseDB) Options() *clickhouse.Options {
	return &clickhouse.Options{
		Addr: []string{db.Addr},
		Auth: clickhouse.Auth{Database: db.Database, Username: db.User, Password: db.Password},
	}
}

type chServer struct {
	addr string
	seq  atomic.Int64
}

var chStart = sync.OnceValues(startClickHouse)

// ClickHouse создаёт для теста отдельную базу ClickHouse и удаляет её по
// завершении теста.
func ClickHouse(t testing.TB) ClickHouseDB {
	t.Helper()
	srv, err := chStart()
	if err != nil {
		t.Fatalf("testkit: запуск ClickHouse: %v", err)
	}
	db := ClickHouseDB{
		Addr:     srv.addr,
		Database: fmt.Sprintf("test_%d", srv.seq.Add(1)),
		User:     chUser,
		Password: chPassword,
	}
	if err := srv.exec(t.Context(), "CREATE DATABASE "+db.Database); err != nil {
		t.Fatalf("testkit: создание базы ClickHouse: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
		defer cancel()
		if err := srv.exec(ctx, "DROP DATABASE IF EXISTS "+db.Database+" SYNC"); err != nil {
			t.Errorf("testkit: удаление базы ClickHouse %s: %v", db.Database, err)
		}
	})
	return db
}

func startClickHouse() (*chServer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	// Кластер alveola из одного узла с Keeper внутри сервера — тот же
	// файл, что у dev (R2.1.3): миграции выполняют ON CLUSTER и создают
	// реплицируемые и распределённые таблицы, как на кластере 2 × 2.
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	c, err := tcclickhouse.Run(ctx, ClickHouseImage,
		tcclickhouse.WithUsername(chUser),
		tcclickhouse.WithPassword(chPassword),
		tcclickhouse.WithDatabase("alveola"),
		tcclickhouse.WithConfigFile(filepath.Join(root, "deploy", "compose", "clickhouse", "cluster.xml")),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return nil, fmt.Errorf("контейнер %s: %w", ClickHouseImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		return nil, err
	}
	port, err := c.MappedPort(ctx, "9000/tcp")
	if err != nil {
		return nil, err
	}
	return &chServer{addr: net.JoinHostPort(host, port.Port())}, nil
}

// exec выполняет DDL от имени пользователя теста в служебной базе
// default: CREATE DATABASE нельзя выполнить, подключившись к ещё не
// существующей базе.
func (s *chServer) exec(ctx context.Context, query string) (err error) {
	conn, err := clickhouse.Open(&clickhouse.Options{
		Addr: []string{s.addr},
		Auth: clickhouse.Auth{Database: "default", Username: chUser, Password: chPassword},
	})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	return conn.Exec(ctx, query)
}
