package amqp

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	amqp091 "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// manifestPath — объекты Messaging Topology Operator (R2.4.1).
const manifestPath = "../../../../deploy/staging/rabbitmq-topology.yaml"

// mtoObject — объект Messaging Topology Operator: общие поля спецификаций
// Exchange, Queue, Binding, Permission.
type mtoObject struct {
	Kind string `yaml:"kind"`
	Spec struct {
		Name            string         `yaml:"name"`
		Vhost           string         `yaml:"vhost"`
		Type            string         `yaml:"type"`
		Durable         *bool          `yaml:"durable"`
		AutoDelete      *bool          `yaml:"autoDelete"`
		Arguments       map[string]any `yaml:"arguments"`
		Source          string         `yaml:"source"`
		Destination     string         `yaml:"destination"`
		DestinationType string         `yaml:"destinationType"`
		RoutingKey      string         `yaml:"routingKey"`
		Permissions     struct {
			Configure string `yaml:"configure"`
			Write     string `yaml:"write"`
			Read      string `yaml:"read"`
		} `yaml:"permissions"`
	} `yaml:"spec"`
}

func loadManifest(t testing.TB) []mtoObject {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash(manifestPath))
	require.NoError(t, err)
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var out []mtoObject
	for {
		var o mtoObject
		err := dec.Decode(&o)
		if errors.Is(err, io.EOF) {
			return out
		}
		require.NoError(t, err)
		out = append(out, o)
	}
}

// manifestPermissions — права пользователя приложения из манифеста.
func manifestPermissions(t testing.TB) (configure, write, read string) {
	t.Helper()
	for _, o := range loadManifest(t) {
		if o.Kind == "Permission" {
			p := o.Spec.Permissions
			return p.Configure, p.Write, p.Read
		}
	}
	t.Fatal("в манифесте нет Permission")
	return "", "", ""
}

// norm приводит значение аргумента к виду amqp091.Table из topology():
// целые — int64, строки — как есть.
func norm(v any) any {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int32:
		return int64(x)
	default:
		return v
	}
}

func normTable(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = norm(v)
	}
	return out
}

// Топология, которую объявляет приложение в dev и тестах (Declare), и
// объекты оператора в кластере совпадают: имена, типы и аргументы очередей
// (брокер отверг бы объявление с другими аргументами), привязки. Иначе
// тесты проверяли бы не ту топологию, что работает в кластере.
func TestTopology_MatchesManifest(t *testing.T) {
	t.Parallel()
	exchanges, queues, bindings := topology()
	gotEx := map[string]string{}
	gotQ := map[string]map[string]any{}
	var gotB []string
	for _, o := range loadManifest(t) {
		switch o.Kind {
		case "Exchange":
			require.NotNil(t, o.Spec.Durable)
			assert.True(t, *o.Spec.Durable, o.Spec.Name)
			assert.Equal(t, "alveola", o.Spec.Vhost)
			gotEx[o.Spec.Name] = o.Spec.Type
		case "Queue":
			require.NotNil(t, o.Spec.Durable)
			assert.True(t, *o.Spec.Durable, o.Spec.Name)
			args := normTable(o.Spec.Arguments)
			args[amqp091.QueueTypeArg] = o.Spec.Type
			gotQ[o.Spec.Name] = args
		case "Binding":
			assert.Equal(t, "queue", o.Spec.DestinationType)
			gotB = append(gotB, fmt.Sprintf("%s→%s key=%q args=%v", o.Spec.Source, o.Spec.Destination,
				o.Spec.RoutingKey, normTable(o.Spec.Arguments)))
		}
	}
	wantEx := map[string]string{}
	for _, e := range exchanges {
		wantEx[e.Name] = e.Kind
	}
	wantQ := map[string]map[string]any{}
	for _, q := range queues {
		wantQ[q.Name] = normTable(q.Args)
	}
	var wantB []string
	for _, b := range bindings {
		wantB = append(wantB, fmt.Sprintf("%s→%s key=%q args=%v", b.Exchange, b.Queue, b.Key, normTable(b.Args)))
	}
	assert.Equal(t, wantEx, gotEx, "обменники")
	assert.Equal(t, wantQ, gotQ, "очереди и их аргументы")
	assert.ElementsMatch(t, wantB, gotB, "привязки")
}

// Права пользователя приложения — наименьшие: публикация только в
// обменники рабочих очередей и ступеней (не в очередь неразобранных),
// чтение только рабочих очередей, объявлять нельзя ничего.
func TestTopology_ManifestPermissions(t *testing.T) {
	t.Parallel()
	configure, write, read := manifestPermissions(t)
	match := func(re, name string) bool { return regexp.MustCompile(re).MatchString(name) }
	for _, name := range []string{ExchangeWork, ExchangeRetry, QueueCritical, QueueDLQ, Ladder[0].Queue} {
		assert.False(t, match(configure, name), "configure %s", name)
	}
	assert.True(t, match(write, ExchangeWork))
	assert.True(t, match(write, ExchangeRetry))
	assert.False(t, match(write, ExchangeDLQ), "в очередь неразобранных приложение не публикует")
	assert.True(t, match(read, QueueCritical))
	assert.True(t, match(read, QueueDefault))
	for _, name := range []string{QueueDLQ, Ladder[0].Queue, Ladder[2].Queue} {
		assert.False(t, match(read, name), "чтение %s", name)
	}
}

// Ступень повтора — по номеру неудавшейся попытки; после последней пауза
// не растёт (как delivery.RetryDelay).
func TestStepFor(t *testing.T) {
	t.Parallel()
	for attempt, want := range map[int]time.Duration{0: time.Second, 1: time.Second, 2: 5 * time.Second,
		3: 15 * time.Second, 7: 15 * time.Second} {
		assert.Equal(t, want, StepFor(attempt, Ladder).TTL, "попытка %d", attempt)
	}
	assert.Equal(t, QueueCritical, QueueOf(PoolCritical))
	assert.Equal(t, QueueDefault, QueueOf(PoolDefault))
}

// Пауза публикации растёт вдвое и упирается в relayMaxBackoff.
func TestRelayBackoff(t *testing.T) {
	t.Parallel()
	got := []time.Duration{}
	for a := 1; a <= 8; a++ {
		got = append(got, relayBackoff(a))
	}
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
		16 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}, got)
}

// Сообщение и его разбор: тело — аргументы доставки, MessageId —
// идентификатор записи журнала, заголовки — попытка, предел и момент
// доступности; WARNING — высокий приоритет, INFO — обычный.
func TestMessageRoundTrip(t *testing.T) {
	t.Parallel()
	args := sampleArgs()
	at := time.UnixMilli(time.Now().UnixMilli())
	msg, err := message(args, 2, Meta{Attempt: 2, MaxAttempts: 4, AvailableAt: at})
	require.NoError(t, err)
	assert.Equal(t, args.DeliveryID.String(), msg.MessageId)
	assert.Equal(t, uint8(msgPriorityHigh), msg.Priority)
	assert.Equal(t, uint8(amqp091.Persistent), msg.DeliveryMode)
	info, err := message(args, 3, Meta{Attempt: 1, MaxAttempts: 4, AvailableAt: at})
	require.NoError(t, err)
	assert.Equal(t, uint8(msgPriorityNormal), info.Priority)

	got, meta, err := decode(amqp091.Delivery{Body: msg.Body, Headers: msg.Headers})
	require.NoError(t, err)
	assert.Equal(t, args.DeliveryID, got.DeliveryID)
	assert.Equal(t, args.Alert.Severity, got.Alert.Severity)
	assert.Equal(t, Meta{Attempt: 2, MaxAttempts: 4, AvailableAt: at}, meta)

	_, _, err = decode(amqp091.Delivery{Body: []byte("{"), Headers: msg.Headers})
	require.Error(t, err, "тело не разбирается")
	_, _, err = decode(amqp091.Delivery{Body: msg.Body})
	require.Error(t, err, "нет заголовков попытки")
}
