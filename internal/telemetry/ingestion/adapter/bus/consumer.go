// Package bus — входной поток конвейера приёма (C4 L4
// 10b/01-raw-consumer.puml): чтение сообщений из источника, передача
// конвейеру и подтверждение источнику ПОСЛЕ обработки.
package bus

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"alveola/internal/telemetry/ingestion/app/pipeline"
)

// Delivery — сообщение источника вместе с подтверждением.
type Delivery struct {
	Message pipeline.RawMessage
	// Ack подтверждает сообщение источнику: после него источник его
	// больше не доставит.
	Ack func() error
}

// MessageSource — источник входного потока (10b/01: порт объявлен в
// пакете-потребителе). Реализации: подписчик MQTT внутри процесса
// (adapter/mqtt, R0–R1, вместо Kafka Connect — 13a, раздел 13) и клиент
// Kafka telemetry.raw (R2). Сигнатуры не содержат типов клиента брокера.
type MessageSource interface {
	// Open подключается к источнику; дальнейшие переподключения —
	// забота источника.
	Open(ctx context.Context) error
	// Poll ждёт очередную выборку (не пустую) или отмены ctx.
	Poll(ctx context.Context) ([]Delivery, error)
	// Close отключается от источника. Неподтверждённые сообщения источник
	// доставит повторно (этой или другой реплике).
	Close(ctx context.Context) error
}

// Pipeline — обработка одного сообщения (реализация — app/pipeline).
type Pipeline interface {
	Process(ctx context.Context, m pipeline.RawMessage) error
}

// Prefetcher — необязательная часть конвейера: подготовка выборки целиком
// до обработки по одному (пакетное разрешение устройств, R2.5.3).
type Prefetcher interface {
	Prefetch(ctx context.Context, batch []pipeline.RawMessage)
}

// RetryPolicy — отсрочка повтора временного отказа.
type RetryPolicy struct {
	Initial time.Duration
	Max     time.Duration
}

// DefaultRetry — от 0,5 до 30 секунд с удвоением: недоступность реестра
// или базы пережидается без потери сообщения и без шторма повторов.
var DefaultRetry = RetryPolicy{Initial: 500 * time.Millisecond, Max: 30 * time.Second}

// RawConsumer читает источник и передаёт сообщения конвейеру.
//
// Политика подтверждения (10b/01, OffsetPolicy): сообщение подтверждается
// только после обработки — публикации в telemetry.validated, отбрасывания
// штатного отказа или перемещения в очередь неразобранных. Временный
// отказ (недоступна зависимость) повторяется с отсрочкой, и следующие
// сообщения ждут: это сохраняет порядок показаний устройства, как пауза
// партиции Kafka (06-data-contracts.md, раздел 3.8: DOWNSTREAM_UNAVAILABLE
// — не DLQ). Итог — доставка «не менее одного раза»: падение после
// публикации и до подтверждения даёт повторную обработку.
type RawConsumer struct {
	src      MessageSource
	pipeline Pipeline
	retry    RetryPolicy
	logger   *slog.Logger
}

// NewRawConsumer собирает потребителя.
func NewRawConsumer(src MessageSource, p Pipeline, retry RetryPolicy, logger *slog.Logger) *RawConsumer {
	if logger == nil {
		logger = slog.Default()
	}
	return &RawConsumer{src: src, pipeline: p, retry: retry, logger: logger}
}

// Run работает до отмены ctx. Отмена — штатная остановка: возвращается
// nil, текущее сообщение остаётся неподтверждённым. nil-потребитель сразу
// возвращает nil.
func (c *RawConsumer) Run(ctx context.Context) error {
	if c == nil {
		// Конвейер не в этом процессе (выделенный сервис, R2.5.3).
		return nil
	}
	if err := c.src.Open(ctx); err != nil {
		return err
	}
	defer func() {
		// Отключение — с собственным пределом: ctx уже отменён.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := c.src.Close(cctx); err != nil {
			c.logger.WarnContext(cctx, "приём телеметрии: отключение от источника", "err", err)
		}
	}()
	for {
		batch, err := c.src.Poll(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		c.prefetch(ctx, batch)
		for _, d := range batch {
			if !c.handle(ctx, d) {
				return nil
			}
		}
	}
}

func (c *RawConsumer) prefetch(ctx context.Context, batch []Delivery) {
	pf, ok := c.pipeline.(Prefetcher)
	if !ok || len(batch) < 2 {
		return
	}
	msgs := make([]pipeline.RawMessage, 0, len(batch))
	for _, d := range batch {
		msgs = append(msgs, d.Message)
	}
	pf.Prefetch(ctx, msgs)
}

// handle обрабатывает сообщение с повторами временного отказа и
// подтверждает его. false — остановка по отмене ctx.
func (c *RawConsumer) handle(ctx context.Context, d Delivery) bool {
	delay := c.retry.Initial
	for {
		err := c.pipeline.Process(ctx, d.Message)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return false
		}
		c.logger.WarnContext(ctx, "приём телеметрии: временный отказ, повтор",
			"err", err, "retry_in", delay.String())
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
		}
		delay = min(delay*2, c.retry.Max)
	}
	if err := d.Ack(); err != nil && !errors.Is(err, context.Canceled) {
		// Подтверждение не дошло (соединение разорвано): брокер доставит
		// сообщение повторно, и оно будет обработано ещё раз.
		c.logger.WarnContext(ctx, "приём телеметрии: подтверждение не отправлено", "err", err)
	}
	return true
}
