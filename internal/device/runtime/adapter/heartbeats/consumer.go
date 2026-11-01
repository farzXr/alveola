// Package heartbeats — подписчик признаков живости на R2: топик
// device.heartbeat.v1, который пишет мост MQTT → Kafka (R2.2.5). На R0–R1 тот
// же поток читает подписчик MQTT в процессе (adapter/mqtt).
package heartbeats

import (
	"context"
	"log/slog"
	"time"

	"alveola/internal/device/runtime/adapter/mqtt"
	"alveola/internal/device/runtime/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus/kafka"
)

// Topic — топик признаков живости.
const Topic = "device.heartbeat.v1"

// Group — группа потребителей Device Runtime (право на группу runtime.* —
// deploy/staging/kafka-users.yaml).
const Group = "runtime.heartbeats"

// Reader — чтение топика (kafka.Reader).
type Reader interface {
	Poll(ctx context.Context) ([]kafka.Record, error)
	Ack(rec kafka.Record) error
	Close(ctx context.Context) error
}

// Consumer читает признаки живости и передаёт их Device Runtime. Как и у
// подписчика MQTT, отказ обработки не повторяется: следующий признак придёт
// через 30 с. Смещение двигается всегда — потеря отдельного признака безвредна
// (06-data-contracts.md, раздел 3.8), очереди неразобранных у топика нет.
type Consumer struct {
	open    func() (Reader, error)
	handler mqtt.Handler
	clock   clock.Clock
	logger  *slog.Logger
}

// New собирает подписчика.
func New(open func() (Reader, error), h mqtt.Handler, clk clock.Clock, logger *slog.Logger) *Consumer {
	if logger == nil {
		logger = slog.Default()
	}
	return &Consumer{open: open, handler: h, clock: clk, logger: logger}
}

// Run читает признаки до отмены ctx.
func (c *Consumer) Run(ctx context.Context) error {
	r, err := c.open()
	if err != nil {
		return err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := r.Close(cctx); err != nil {
			c.logger.WarnContext(cctx, "признаки живости: отключение от топика", "err", err)
		}
	}()
	for {
		recs, err := r.Poll(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		for _, rec := range recs {
			c.handle(ctx, rec)
			if err := r.Ack(rec); err != nil {
				return err
			}
		}
	}
}

// handle учитывает признак. Опорное время — приём мостом (метка записи), а не
// чтение: задержка топика не продлевает срок молчащего устройства.
func (c *Consumer) handle(ctx context.Context, rec kafka.Record) {
	// Признак старше порога потери связи ничего не значит: устройство за это
	// время могло уйти. После остановки приложения в топике лежат именно такие.
	if c.clock.Now().Sub(rec.Time) > domain.HeartbeatTimeout {
		return
	}
	id, err := mqtt.Parse(string(rec.Key), rec.Value)
	if err != nil {
		c.logger.DebugContext(ctx, "признаки живости: запись отброшена", "key", string(rec.Key), "err", err)
		return
	}
	if err := c.handler.OnHeartbeat(ctx, id, rec.Time); err != nil && ctx.Err() == nil {
		c.logger.WarnContext(ctx, "признаки живости: признак не учтён", "device_id", id, "err", err)
	}
}
