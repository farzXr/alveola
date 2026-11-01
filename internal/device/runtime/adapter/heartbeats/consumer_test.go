package heartbeats

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/runtime/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus/kafka"
)

var now = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

// fakeReader отдаёт одну выборку, затем ошибку after либо ждёт отмены.
type fakeReader struct {
	recs   []kafka.Record
	after  error
	acked  int
	closed bool
}

func (f *fakeReader) Poll(ctx context.Context) ([]kafka.Record, error) {
	if f.recs != nil {
		recs := f.recs
		f.recs = nil
		return recs, nil
	}
	if f.after != nil {
		return nil, f.after
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (f *fakeReader) Ack(kafka.Record) error {
	f.acked++
	return nil
}

func (f *fakeReader) Close(context.Context) error {
	f.closed = true
	return nil
}

type beat struct {
	id uuid.UUID
	at time.Time
}

type fakeHandler struct {
	beats []beat
	err   error
}

func (h *fakeHandler) OnHeartbeat(_ context.Context, id uuid.UUID, at time.Time) error {
	h.beats = append(h.beats, beat{id, at})
	return h.err
}

func record(id uuid.UUID, at time.Time) kafka.Record {
	return kafka.Record{Key: []byte("devices/" + id.String() + "/heartbeat"), Value: []byte(`{}`), Time: at}
}

// run обрабатывает выборку r и завершается ошибкой stop.
func run(t *testing.T, r *fakeReader, h *fakeHandler) {
	t.Helper()
	stop := errors.New("конец выборок")
	r.after = stop
	c := New(func() (Reader, error) { return r, nil }, h, clock.NewFake(now), nil)
	require.ErrorIs(t, c.Run(t.Context()), stop)
	assert.True(t, r.closed, "чтение закрыто при выходе")
}

// Опорное время признака — приём мостом, а не чтение из топика: задержка топика
// не продлевает срок молчащего устройства.
func TestConsumer_PassesHeartbeatWithBridgeTime(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	at := now.Add(-5 * time.Second)
	r, h := &fakeReader{recs: []kafka.Record{record(id, at)}}, &fakeHandler{}
	run(t, r, h)
	assert.Equal(t, []beat{{id, at}}, h.beats)
	assert.Equal(t, 1, r.acked)
}

// Признак старше порога потери связи ничего не значит: после простоя приложения
// в топике лежат именно такие, и они не должны возвращать устройства в ONLINE.
func TestConsumer_DropsStaleHeartbeat(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	fresh := now.Add(-domain.HeartbeatTimeout)
	stale := now.Add(-domain.HeartbeatTimeout - time.Second)
	r, h := &fakeReader{recs: []kafka.Record{record(id, stale), record(id, fresh)}}, &fakeHandler{}
	run(t, r, h)
	assert.Equal(t, []beat{{id, fresh}}, h.beats)
	assert.Equal(t, 2, r.acked, "смещение двигается и за отброшенным признаком")
}

// Запись, которую нельзя разобрать, не останавливает чтение: очереди
// неразобранных у топика нет (06-data-contracts.md, раздел 3.8).
func TestConsumer_SkipsMalformed(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	r := &fakeReader{recs: []kafka.Record{
		{Key: []byte("devices/not-uuid/heartbeat"), Value: []byte(`{}`), Time: now},
		{Key: []byte("devices/" + id.String() + "/heartbeat"), Value: []byte(`[`), Time: now},
		{Key: []byte("devices/" + id.String() + "/telemetry"), Value: []byte(`{}`), Time: now},
		record(id, now),
	}}
	h := &fakeHandler{}
	run(t, r, h)
	assert.Equal(t, []beat{{id, now}}, h.beats)
	assert.Equal(t, 4, r.acked)
}

// Отказ обработки не повторяется: следующий признак придёт через 30 с.
func TestConsumer_HandlerFailureDoesNotStop(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	r := &fakeReader{recs: []kafka.Record{record(id, now), record(id, now)}}
	h := &fakeHandler{err: errors.New("хранилище недоступно")}
	run(t, r, h)
	assert.Len(t, h.beats, 2)
	assert.Equal(t, 2, r.acked)
}

func TestConsumer_StopsOnCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	r := &fakeReader{}
	done := make(chan error, 1)
	c := New(func() (Reader, error) { return r, nil }, &fakeHandler{}, clock.NewFake(now), nil)
	go func() { done <- c.Run(ctx) }()
	cancel()
	require.NoError(t, <-done)
	assert.True(t, r.closed)
}

func TestConsumer_OpenFailure(t *testing.T) {
	t.Parallel()
	refused := errors.New("отказ")
	c := New(func() (Reader, error) { return nil, refused }, &fakeHandler{}, clock.NewFake(now), nil)
	require.ErrorIs(t, c.Run(t.Context()), refused)
}
