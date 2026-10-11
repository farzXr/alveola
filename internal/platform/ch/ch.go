package ch

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"alveola/internal/platform/config"
)

// connectTimeout ограничивает проверку соединения при старте, как у
// пула PostgreSQL: недоступное хранилище — понятная ошибка, а не
// зависание.
const connectTimeout = 10 * time.Second

// Options — параметры подключения к базе cfg.Database.
func Options(cfg config.CH) *clickhouse.Options {
	return &clickhouse.Options{
		Addr: []string{cfg.Addr},
		Auth: clickhouse.Auth{
			Database: cfg.Database,
			Username: cfg.User,
			Password: cfg.Password.Reveal(),
		},
		DialTimeout: connectTimeout,
		// Сжатие нативного протокола: показания хорошо сжимаются, а
		// канал до ClickHouse — общий с остальным трафиком узла.
		Compression: &clickhouse.Compression{Method: clickhouse.CompressionLZ4},
	}
}

// New открывает соединение и проверяет его. Возвращаемая функция
// закрывает соединение; её вызывает cleanup Wire-инжектора.
func New(ctx context.Context, cfg config.CH) (driver.Conn, func(), error) {
	conn, err := clickhouse.Open(Options(cfg))
	if err != nil {
		return nil, nil, fmt.Errorf("ch: подключение: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := conn.Ping(pctx); err != nil {
		_ = conn.Close() //nolint:errcheck // соединение не открылось, закрываем пул драйвера
		return nil, nil, fmt.Errorf("ch: нет соединения с %s: %w", cfg.Addr, err)
	}
	return conn, func() { _ = conn.Close() }, nil //nolint:errcheck // остановка процесса
}
