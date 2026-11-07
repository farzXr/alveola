package bus_test

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/telemetry/ingestion/adapter/bus"
	"alveola/internal/telemetry/ingestion/adapter/bus/mocks"
	"alveola/internal/telemetry/ingestion/app/pipeline"
)

var fastRetry = bus.RetryPolicy{Initial: time.Millisecond, Max: 4 * time.Millisecond}

// Сообщение подтверждается только после успешной обработки; временный
// отказ повторяется, пока не пройдёт (10b/01, OffsetPolicy).
func TestRawConsumer_AckAfterProcessWithRetry(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var acks atomic.Int32
	msg := pipeline.RawMessage{Key: []byte("device-1")}
	src := mocks.NewMessageSource(t)
	src.EXPECT().Open(mock.Anything).Return(nil)
	src.EXPECT().Poll(mock.Anything).Return([]bus.Delivery{{
		Message: msg,
		Ack:     func() error { acks.Add(1); cancel(); return nil },
	}}, nil).Once()
	src.EXPECT().Poll(mock.Anything).RunAndReturn(func(ctx context.Context) ([]bus.Delivery, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}).Maybe()
	src.EXPECT().Close(mock.Anything).Return(nil)

	p := mocks.NewPipeline(t)
	transient := errors.New("реестр устройств недоступен")
	p.EXPECT().Process(mock.Anything, msg).Return(transient).Twice()
	p.EXPECT().Process(mock.Anything, msg).Return(nil).Once()

	require.NoError(t, bus.NewRawConsumer(src, p, fastRetry, nil).Run(ctx))
	assert.Equal(t, int32(1), acks.Load(), "подтверждение — одно и после успешной обработки")
}

// Остановка во время повторов не подтверждает сообщение: брокер
// переотправит его (этой или другой реплике), и оно не потеряется.
func TestRawConsumer_StopDuringRetryDoesNotAck(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	src := mocks.NewMessageSource(t)
	src.EXPECT().Open(mock.Anything).Return(nil)
	src.EXPECT().Poll(mock.Anything).Return([]bus.Delivery{{
		Message: pipeline.RawMessage{},
		Ack: func() error {
			t.Error("неподтверждаемое сообщение подтверждено")
			return nil
		},
	}}, nil).Once()
	src.EXPECT().Close(mock.Anything).Return(nil)

	p := mocks.NewPipeline(t)
	var calls atomic.Int32
	p.EXPECT().Process(mock.Anything, mock.Anything).RunAndReturn(func(context.Context, pipeline.RawMessage) error {
		if calls.Add(1) == 3 {
			cancel()
		}
		return errors.New("база недоступна")
	})

	require.NoError(t, bus.NewRawConsumer(src, p, fastRetry, nil).Run(ctx), "отмена — штатная остановка")
	assert.GreaterOrEqual(t, calls.Load(), int32(3))
}

// Отказ подключения к источнику — ошибка Run: процесс не работает без
// входного потока молча.
func TestRawConsumer_OpenFailure(t *testing.T) {
	t.Parallel()
	src := mocks.NewMessageSource(t)
	src.EXPECT().Open(mock.Anything).Return(errors.New("неверный адрес брокера"))
	err := bus.NewRawConsumer(src, mocks.NewPipeline(t), fastRetry, nil).Run(t.Context())
	require.Error(t, err)
}

// prefetching — конвейер с подготовкой выборки: порядок вызовов.
type prefetching struct{ calls []string }

func (p *prefetching) Prefetch(_ context.Context, batch []pipeline.RawMessage) {
	p.calls = append(p.calls, "prefetch:"+strconv.Itoa(len(batch)))
}

func (p *prefetching) Process(_ context.Context, m pipeline.RawMessage) error {
	p.calls = append(p.calls, "process:"+string(m.Key))
	return nil
}

// Выборка из нескольких сообщений готовится целиком до обработки по
// одному (R2.5.3); выборка из одного — нет.
func TestRawConsumer_PrefetchBeforeBatch(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	deliveries := func(keys ...string) []bus.Delivery {
		out := make([]bus.Delivery, 0, len(keys))
		for _, k := range keys {
			out = append(out, bus.Delivery{Message: pipeline.RawMessage{Key: []byte(k)}, Ack: func() error { return nil }})
		}
		return out
	}
	src := mocks.NewMessageSource(t)
	src.EXPECT().Open(mock.Anything).Return(nil)
	src.EXPECT().Poll(mock.Anything).Return(deliveries("a", "b"), nil).Once()
	src.EXPECT().Poll(mock.Anything).RunAndReturn(func(context.Context) ([]bus.Delivery, error) {
		cancel()
		return deliveries("c"), nil
	}).Once()
	src.EXPECT().Close(mock.Anything).Return(nil)

	p := &prefetching{}
	require.NoError(t, bus.NewRawConsumer(src, p, fastRetry, nil).Run(ctx))
	assert.Equal(t, []string{"prefetch:2", "process:a", "process:b"}, p.calls)
}

// Конвейер не в этом процессе: nil-потребитель сразу завершается.
func TestRawConsumer_NilRun(t *testing.T) {
	t.Parallel()
	var c *bus.RawConsumer
	assert.NoError(t, c.Run(t.Context()))
}
