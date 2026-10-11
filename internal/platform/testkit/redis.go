package testkit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"
)

// redisDatabases — число логических баз Redis по умолчанию (databases 16).
const redisDatabases = 16

// RedisDB — логическая база Redis, выделенная одному тесту. Поля
// повторяют раздел конфигурации redis (00-conventions.md, раздел 5).
type RedisDB struct {
	// Addr — host:port.
	Addr string
	// DB — номер логической базы.
	DB int
}

// Options возвращает параметры подключения go-redis к базе теста.
func (db RedisDB) Options() *redis.Options {
	return &redis.Options{Addr: db.Addr, DB: db.DB}
}

type redisServer struct {
	addr string
	// free — номера свободных логических баз. Тест забирает номер и
	// возвращает его по завершении; семнадцатый параллельный тест ждёт.
	free chan int
}

var redisStart = sync.OnceValues(startRedis)

// Redis выделяет тесту пустую логическую базу Redis. База очищается при
// выдаче и возвращается в пул по завершении теста.
func Redis(t testing.TB) RedisDB {
	t.Helper()
	srv, err := redisStart()
	if err != nil {
		t.Fatalf("testkit: запуск Redis: %v", err)
	}
	var n int
	select {
	case n = <-srv.free:
	case <-t.Context().Done():
		t.Fatalf("testkit: нет свободной базы Redis: %v", t.Context().Err())
	}
	t.Cleanup(func() { srv.free <- n })

	db := RedisDB{Addr: srv.addr, DB: n}
	client := redis.NewClient(db.Options())
	flushErr := client.FlushDB(t.Context()).Err()
	if err := errors.Join(flushErr, client.Close()); err != nil {
		t.Fatalf("testkit: очистка базы Redis %d: %v", n, err)
	}
	return db
}

func startRedis() (*redisServer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	c, err := tcredis.Run(ctx, RedisImage)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return nil, fmt.Errorf("контейнер %s: %w", RedisImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		return nil, err
	}
	port, err := c.MappedPort(ctx, "6379/tcp")
	if err != nil {
		return nil, err
	}
	srv := &redisServer{addr: net.JoinHostPort(host, port.Port()), free: make(chan int, redisDatabases)}
	for i := range redisDatabases {
		srv.free <- i
	}
	return srv, nil
}
