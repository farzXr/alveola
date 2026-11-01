package rawkafka

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/telemetry/ingestion/adapter/mqtt"
)

type fakeReader struct {
	recs   []kafka.Record
	err    error
	acked  [][]byte
	closed int
}

func (f *fakeReader) Poll(context.Context) ([]kafka.Record, error) { return f.recs, f.err }

func (f *fakeReader) Ack(rec kafka.Record) error {
	f.acked = append(f.acked, rec.Value)
	return nil
}

func (f *fakeReader) Close(context.Context) error {
	f.closed++
	return nil
}

func opened(t *testing.T, r *fakeReader) *Source {
	t.Helper()
	s := NewSource(func() (Reader, error) { return r, nil })
	require.NoError(t, s.Open(t.Context()))
	return s
}

// Запись моста: устройство — из ключа-топика (его проверил ACL брокера), тело не
// меняется, момент приёма — метка записи, а не момент чтения.
func TestSource_BridgeRecord(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	const id = "0190a0b0-0000-7000-8000-000000000001"
	key, value := "devices/"+id+"/telemetry", []byte(`{"co2_ppm":800}`)
	r := &fakeReader{recs: []kafka.Record{{Key: []byte(key), Value: value, Time: at}}}

	got, err := opened(t, r).Poll(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 1)
	m := got[0].Message
	assert.Equal(t, id, string(m.Key))
	assert.Equal(t, value, m.Value)
	assert.Equal(t, at, m.ReceivedAt)
	assert.Equal(t, map[string]string{mqtt.HeaderTopic: key}, m.Headers)
}

// Запись с чужим ключом идёт дальше без устройства: конвейер отправит её в
// очередь неразобранных, а не примет чужие данные за показание.
func TestSource_ForeignKey(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", "other", "devices/a/heartbeat", "devices/a/b/telemetry"} {
		r := &fakeReader{recs: []kafka.Record{{Key: []byte(key)}}}
		got, err := opened(t, r).Poll(t.Context())
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Empty(t, got[0].Message.Key, key)
	}
}

// Запись, переигранная из очереди неразобранных (R2.2.4): ключ уже устройство,
// а не топик. Без заголовков она вернулась бы в очередь как SCHEMA_INVALID, а её
// момент приёма стал бы моментом переигрывания.
func TestSource_ReplayedRecord(t *testing.T) {
	t.Parallel()
	const id = "0190a0b0-0000-7000-8000-000000000001"
	received := time.Date(2026, 10, 30, 8, 0, 0, 123, time.UTC)
	replayed := received.Add(48 * time.Hour)
	r := &fakeReader{recs: []kafka.Record{{Key: []byte(id), Time: replayed, Headers: map[string]string{
		mqtt.HeaderTopic: "devices/" + id + "/telemetry",
		headerReceivedAt: received.Format(time.RFC3339Nano),
	}}}}

	got, err := opened(t, r).Poll(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, id, string(got[0].Message.Key))
	assert.True(t, received.Equal(got[0].Message.ReceivedAt), got[0].Message.ReceivedAt)
}

func TestSource_ReplayedRecordWithoutReceivedAt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 30, 8, 0, 0, 0, time.UTC)
	r := &fakeReader{recs: []kafka.Record{{Time: at, Headers: map[string]string{mqtt.HeaderTopic: "devices/a/telemetry"}}}}
	got, err := opened(t, r).Poll(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "a", string(got[0].Message.Key))
	assert.Equal(t, at, got[0].Message.ReceivedAt)
}

// Смещение двигает только подтверждение конвейера, и только своей записи.
func TestSource_AckOfEachRecord(t *testing.T) {
	t.Parallel()
	r := &fakeReader{recs: []kafka.Record{{Value: []byte("a")}, {Value: []byte("b")}}}
	got, err := opened(t, r).Poll(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Empty(t, r.acked)
	require.NoError(t, got[1].Ack())
	assert.Equal(t, [][]byte{[]byte("b")}, r.acked)
}

func TestSource_Errors(t *testing.T) {
	t.Parallel()
	refused := errors.New("отказ")
	require.ErrorIs(t, NewSource(func() (Reader, error) { return nil, refused }).Open(t.Context()), refused)

	s := opened(t, &fakeReader{err: refused})
	_, err := s.Poll(t.Context())
	require.ErrorIs(t, err, refused)
}

func TestSource_Close(t *testing.T) {
	t.Parallel()
	require.NoError(t, NewSource(nil).Close(t.Context()), "источник без Open закрывать нечего")
	r := &fakeReader{}
	require.NoError(t, opened(t, r).Close(t.Context()))
	assert.Equal(t, 1, r.closed)
}
