//go:build integration

package kafka

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/platform/testkit"
)

func produceRaw(t *testing.T, b testkit.KafkaBroker, topic string, recs ...*kgo.Record) {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(b.Brokers...))
	require.NoError(t, err)
	defer cl.Close()
	for _, r := range recs {
		r.Topic = topic
	}
	require.NoError(t, cl.ProduceSync(t.Context(), recs...).FirstErr())
}

func pollWithin(t *testing.T, r *Reader, want int) []Record {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var out []Record
	for len(out) < want {
		recs, err := r.Poll(ctx)
		require.NoError(t, err)
		out = append(out, recs...)
	}
	return out
}

func closeReader(t *testing.T, r *Reader) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 15*time.Second)
	defer cancel()
	require.NoError(t, r.Close(ctx))
}

// Запись моста читается как есть. Смещение группы двигает только Ack: после
// остановки неподтверждённое прочитает следующий участник (US-403: сбой
// потребителя не теряет показание).
func TestReader_OnlyAckedRecordsAreCommitted(t *testing.T) {
	t.Parallel()
	b := testkit.Kafka(t)
	topic, group := b.Topic(t, "raw"), "group-"+uuid.NewString()[:8]
	b.CreateTopics(t, 1, topic)
	at := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	produceRaw(t, b, topic,
		&kgo.Record{Key: []byte("a"), Value: []byte("1"), Timestamp: at,
			Headers: []kgo.RecordHeader{{Key: "h", Value: []byte("x")}}},
		&kgo.Record{Key: []byte("a"), Value: []byte("2")},
		&kgo.Record{Key: []byte("a"), Value: []byte("3")})

	first, err := NewReader(Options{Brokers: b.Brokers}, "p", topic, group, false)
	require.NoError(t, err)
	recs := pollWithin(t, first, 3)
	require.Equal(t, []byte("1"), recs[0].Value)
	assert.Equal(t, []byte("a"), recs[0].Key)
	assert.Equal(t, map[string]string{"h": "x"}, recs[0].Headers)
	assert.True(t, at.Equal(recs[0].Time), "метка записи, а не момент чтения: %s", recs[0].Time)
	require.NoError(t, first.Ack(recs[0]))
	closeReader(t, first)

	second, err := NewReader(Options{Brokers: b.Brokers}, "p", topic, group, false)
	require.NoError(t, err)
	defer closeReader(t, second)
	recs = pollWithin(t, second, 2)
	assert.Equal(t, []byte("2"), recs[0].Value, "неподтверждённая запись прочитана снова")
	assert.Equal(t, []byte("3"), recs[1].Value)
}

// Новая группа: показания — с начала топика, признаки живости — с конца.
func TestReader_StartPosition(t *testing.T) {
	t.Parallel()
	b := testkit.Kafka(t)
	topic := b.Topic(t, "raw")
	b.CreateTopics(t, 1, topic)
	produceRaw(t, b, topic, &kgo.Record{Value: []byte("старая")})

	fromStart, err := NewReader(Options{Brokers: b.Brokers}, "p", topic, "start-"+uuid.NewString()[:8], false)
	require.NoError(t, err)
	defer closeReader(t, fromStart)
	assert.Equal(t, []byte("старая"), pollWithin(t, fromStart, 1)[0].Value)

	fromEnd, err := NewReader(Options{Brokers: b.Brokers}, "p", topic, "end-"+uuid.NewString()[:8], true)
	require.NoError(t, err)
	defer closeReader(t, fromEnd)
	// Группа получает раздел не сразу, и «конец» определён только с этого
	// момента: запись повторяется, пока чтение не вернёт что-нибудь.
	var got []Record
	require.Eventually(t, func() bool {
		produceRaw(t, b, topic, &kgo.Record{Value: []byte("новая")})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		var err error
		got, err = fromEnd.Poll(ctx)
		return err == nil && len(got) > 0
	}, 45*time.Second, 10*time.Millisecond)
	assert.Equal(t, []byte("новая"), got[0].Value)
}

// Отказ брокера в правах — ошибка Poll: дефект развёртывания, а не тишина в
// топике.
func TestReader_DeniedIsAnError(t *testing.T) {
	t.Parallel()
	b := testkit.Kafka(t)
	topic := b.Topic(t, "raw")
	b.CreateTopics(t, 1, topic)
	stranger := "stranger-" + uuid.NewString()[:8]
	passwords := b.ApplyUsers(t, []testkit.KafkaUser{{Name: stranger}})
	creds := func(_ context.Context, principal string) (string, error) { return passwords[principal], nil }
	r, err := NewReader(Options{Brokers: b.SASLBrokers, Credentials: creds}, stranger, topic, "g-"+uuid.NewString()[:8], false)
	require.NoError(t, err)
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		assert.NoError(t, r.Close(ctx), "подтверждённого нет, фиксировать нечего")
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err = r.Poll(ctx)
	require.ErrorIs(t, err, kerr.TopicAuthorizationFailed)
}

func TestReader_AckOfForeignRecord(t *testing.T) {
	t.Parallel()
	r := &Reader{}
	require.Error(t, r.Ack(Record{}))
}
