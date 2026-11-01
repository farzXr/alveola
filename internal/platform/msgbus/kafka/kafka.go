package kafka

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl/scram"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/avro"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
)

// Credentials возвращает пароль SCRAM-SHA-512 принципала. Вызывается при
// каждой аутентификации соединения: смена пароля (новый Secret) доходит
// до новых соединений без перезапуска.
type Credentials func(ctx context.Context, principal string) (string, error)

// Options — параметры шины. Нулевые значения заменяются умолчаниями.
type Options struct {
	// Brokers — начальные адреса брокеров host:port. Обязательны.
	Brokers []string
	// TLS — TLS к брокерам; nil — без TLS (dev и тесты).
	TLS *tls.Config
	// Credentials — пароли принципалов; nil — без SASL (dev и тесты).
	// С паролями у каждой исходящей таблицы и каждой подписки обязан быть
	// принципал (TablePrincipals, ConsumerPrincipal).
	Credentials Credentials
	// TablePrincipals — принципал публикатора исходящей таблицы:
	// владелец таблицы (deploy/staging/kafka-users.yaml).
	TablePrincipals map[outbox.Table]string
	// ConsumerPrincipal — принципал подписки по имени потребителя.
	ConsumerPrincipal func(consumer string) (string, bool)
	// DeadLetters — таблица неразобранных сообщений (R0.2.10): обязательна.
	// Сюда и в топик <топик>.dlq.vN (Put, R2.2.4) уходит событие, обработка
	// которого отказала из-за дефекта данных, и событие, попытки обработки
	// которого исчерпаны; таблицу шина очищает по сроку хранения.
	DeadLetters *msgbus.FailedMessages
	// MaxAttempts — попыток обработки события до признания отказа (25,
	// как у внутрипроцессной шины).
	MaxAttempts int
	// MinBackoff, MaxBackoff — отсрочка повтора после временного отказа:
	// удваивается с каждой попыткой от MinBackoff (1 с) до MaxBackoff
	// (5 мин). Раздел стоит всё время отсрочки, поэтому предел меньше, чем
	// у очереди river R0–R1 (attempt⁴ секунд): 25 попыток — около полутора
	// часов, а не трёх недель.
	MinBackoff, MaxBackoff time.Duration
	// Retention — срок хранения завершённых доставок (7 суток, срок
	// хранения топиков): в его пределах повтор события отсекается по
	// event_id.
	Retention time.Duration
	// CleanupInterval — период очистки журнала доставок и очереди
	// неразобранных (1 ч).
	CleanupInterval time.Duration
	// DeliveryTimeout — предельное время записи пакета в Kafka (30 с):
	// по его истечении пакет возвращается публикатору outbox и будет
	// повторён с отсрочкой.
	DeliveryTimeout time.Duration
	// Producer — значение заголовка producer (06-data-contracts.md,
	// раздел 3.0): имя и версия сервиса.
	Producer string
	// Outbox — параметры публикаторов outbox, которые запускает шина.
	Outbox outbox.PublisherOptions
	// Registry — реестр схем (R2.2.3): тело события пишется в Kafka
	// двоичным Avro в формате Confluent с заголовком schema_id, читается по
	// схеме записавшего. nil — тело JSON без schema_id (dev и тесты без
	// реестра; вне dev конфигурация требует реестр). Читаются оба вида тела
	// при любом значении: записи R2.2.2 и dev — JSON.
	Registry Registry
	// Catalog — Avro-схемы топиков; nil — каталог gen/avro, встроенный в
	// бинарь. Используется только с Registry.
	Catalog *avro.Catalog
	// AutoCreateTopics — создавать недостающие топики (только dev: брокер
	// compose с одним узлом). В кластере топики — ресурсы KafkaTopic
	// (deploy/staging/kafka-topics.yaml), и недостающий топик подписки —
	// ожидание, а не создание.
	AutoCreateTopics bool
	// ClientOptions — дополнительные параметры всех клиентов Kafka.
	ClientOptions []kgo.Opt
	// Logger — журнал; по умолчанию slog.Default().
	Logger *slog.Logger
	// MeterProvider — метрики; по умолчанию глобальный провайдер.
	MeterProvider metric.MeterProvider
}

func (o Options) withDefaults() Options {
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 25
	}
	if o.MinBackoff <= 0 {
		o.MinBackoff = time.Second
	}
	if o.MaxBackoff < o.MinBackoff {
		o.MaxBackoff = max(5*time.Minute, o.MinBackoff)
	}
	if o.Retention <= 0 {
		o.Retention = 7 * 24 * time.Hour
	}
	if o.CleanupInterval <= 0 {
		o.CleanupInterval = time.Hour
	}
	if o.DeliveryTimeout <= 0 {
		o.DeliveryTimeout = 30 * time.Second
	}
	if o.Producer == "" {
		o.Producer = "alveola"
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.MeterProvider == nil {
		o.MeterProvider = otelapi.GetMeterProvider()
	}
	if o.Outbox.Logger == nil {
		o.Outbox.Logger = o.Logger
	}
	if o.Outbox.MeterProvider == nil {
		o.Outbox.MeterProvider = o.MeterProvider
	}
	return o
}

// Bus — шина на Kafka. Реализует msgbus.Subscriber; публикатор для модуля
// выдаёт Publisher.
type Bus struct {
	pool   *pg.Pool
	clock  clock.Clock
	opts   Options
	m      busMetrics
	logger *slog.Logger
	// schemas — кодирование Avro по реестру; nil — тело JSON (Options.Registry).
	schemas *schemas
	// producers — клиенты записи по принципалам: публикаторы outbox и
	// очереди неразобранных одного принципала делят клиента.
	producers map[string]*kgo.Client
	// fatal — отказ, при котором шина не может работать: брокер отверг
	// права принципала. Run возвращает первую такую ошибку.
	fatal chan error

	mu         sync.Mutex
	running    bool
	subs       []msgbus.Subscription
	consumers  map[string]bool
	publishers map[outbox.Table]*tablePublisher
}

// New создаёт шину. Подписки и публикаторы регистрируются до Run.
func New(pool *pg.Pool, clk clock.Clock, opts Options) (*Bus, error) {
	opts = opts.withDefaults()
	if opts.DeadLetters == nil {
		return nil, errors.New("msgbus/kafka: шина без очереди неразобранных сообщений не создаётся (NFR-REL-2)")
	}
	if len(opts.Brokers) == 0 {
		return nil, errors.New("msgbus/kafka: не заданы адреса брокеров")
	}
	m, err := newBusMetrics(opts.MeterProvider)
	if err != nil {
		return nil, err
	}
	var sc *schemas
	if opts.Registry != nil {
		catalog := opts.Catalog
		if catalog == nil {
			if catalog, err = avro.Embedded(); err != nil {
				return nil, err
			}
		}
		sc = newSchemas(catalog, opts.Registry)
	}
	return &Bus{
		schemas:    sc,
		pool:       pool,
		clock:      clk,
		opts:       opts,
		m:          m,
		logger:     opts.Logger,
		fatal:      make(chan error, 1),
		consumers:  map[string]bool{},
		publishers: map[outbox.Table]*tablePublisher{},
		producers:  map[string]*kgo.Client{},
	}, nil
}

// ErrStarted — регистрация после запуска шины.
var ErrStarted = errors.New("msgbus/kafka: шина уже запущена; подписки и публикаторы регистрируются до Run")

// ErrNoPrincipal — у таблицы или подписки нет принципала Kafka: с паролями
// подключиться ей нечем.
var ErrNoPrincipal = errors.New("msgbus/kafka: не задан принципал Kafka")

// Subscribe регистрирует подписку (msgbus.Subscriber).
func (b *Bus) Subscribe(s msgbus.Subscription) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if _, err := b.consumerPrincipal(s.Consumer); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running {
		return ErrStarted
	}
	if b.consumers[s.Consumer] {
		return fmt.Errorf("%w: %s", msgbus.ErrDuplicateConsumer, s.Consumer)
	}
	b.consumers[s.Consumer] = true
	b.subs = append(b.subs, s)
	return nil
}

// Publisher возвращает публикатор модуля, пишущий в outbox схемы t, и
// регистрирует публикатор outbox этой таблицы, передающий события в
// Kafka. Повторный вызов для той же таблицы возвращает тот же публикатор.
func (b *Bus) Publisher(t outbox.Table) (msgbus.Publisher, error) {
	principal, err := b.tablePrincipal(t)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if p, ok := b.publishers[t]; ok {
		return p, nil
	}
	if b.running {
		return nil, ErrStarted
	}
	w, err := outbox.NewWriter(t, b.clock)
	if err != nil {
		return nil, err
	}
	s := &sink{bus: b, table: t, principal: principal}
	// Шина берёт из таблицы только доменные события: записи RELATION той же
	// таблицы (tenants, devices) публикует в движок авторизации отдельный
	// процесс (alveola outbox-publisher, R1.3.2).
	opts := b.opts.Outbox
	opts.Kinds = []outbox.Kind{outbox.KindDomainEvent}
	relay, err := outbox.NewPublisher(b.pool, t, s, opts)
	if err != nil {
		return nil, err
	}
	p := &tablePublisher{writer: w, relay: relay, sink: s}
	b.publishers[t] = p
	return p, nil
}

func (b *Bus) tablePrincipal(t outbox.Table) (string, error) {
	if p, ok := b.opts.TablePrincipals[t]; ok && p != "" {
		return p, nil
	}
	if b.opts.Credentials != nil {
		return "", fmt.Errorf("%w: исходящая таблица %s", ErrNoPrincipal, t)
	}
	return "outbox." + string(t), nil
}

func (b *Bus) consumerPrincipal(consumer string) (string, error) {
	if b.opts.ConsumerPrincipal != nil {
		if p, ok := b.opts.ConsumerPrincipal(consumer); ok && p != "" {
			return p, nil
		}
	}
	if b.opts.Credentials != nil {
		return "", fmt.Errorf("%w: потребитель %s", ErrNoPrincipal, consumer)
	}
	return consumer, nil
}

// Run подключает публикаторы и подписки к Kafka и работает до отмены ctx.
// Перед чтением проверяет права подписок (раздел doc.go «Права»): отказ
// брокера в правах на топик или группу возвращается сразу, недоступность
// брокера — ожидание с повтором. Остановка мягкая: выполняемые обработчики
// завершаются (не дольше stopTimeout), обработанные смещения фиксируются,
// реплика покидает группы — её разделы сразу получают остальные.
func (b *Bus) Run(ctx context.Context) error {
	b.mu.Lock()
	b.running = true
	subs := slices.Clone(b.subs)
	pubs := make([]*tablePublisher, 0, len(b.publishers))
	for _, p := range b.publishers {
		pubs = append(pubs, p)
	}
	b.mu.Unlock()

	consumers := make([]*consumer, 0, len(subs))
	defer func() {
		for _, c := range consumers {
			c.cl.CloseAllowingRebalance()
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		for principal, cl := range b.producers {
			cl.Close()
			delete(b.producers, principal)
		}
	}()
	for _, p := range pubs {
		cl, err := b.producer(p.sink.principal)
		if err != nil {
			return err
		}
		p.sink.cl = cl
	}
	for _, s := range subs {
		c, err := newConsumer(b, s)
		if err != nil {
			return err
		}
		consumers = append(consumers, c)
	}
	if err := b.checkSubscriptions(ctx, consumers); err != nil {
		return err
	}
	b.warnPending(ctx)

	g, gctx := errgroup.WithContext(ctx)
	for _, p := range pubs {
		g.Go(func() error { return p.relay.Run(gctx) })
	}
	for _, c := range consumers {
		g.Go(func() error { return c.run(gctx) })
	}
	g.Go(func() error { return b.cleanupLoop(gctx) })
	g.Go(func() error {
		select {
		case <-gctx.Done():
			return nil
		case err := <-b.fatal:
			return err
		}
	})
	return g.Wait()
}

// stopTimeout — сколько ждать выполняемых обработчиков при остановке.
// Меньше http.shutdown_timeout (20 с) и terminationGracePeriodSeconds пода
// (как у внутрипроцессной шины).
const stopTimeout = 10 * time.Second

// producer возвращает клиента записи принципала principal. Клиентов
// закрывает Run при завершении; очередь неразобранных вызывается и не из
// шины (конвейер приёма), поэтому клиент заводится при первой записи.
func (b *Bus) producer(principal string) (*kgo.Client, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cl, ok := b.producers[principal]; ok {
		return cl, nil
	}
	cl, err := b.client(principal, producerOpts()...)
	if err != nil {
		return nil, err
	}
	b.producers[principal] = cl
	return cl, nil
}

// client возвращает клиента Kafka принципала principal.
func (b *Bus) client(principal string, extra ...kgo.Opt) (*kgo.Client, error) {
	return newClient(b.opts, principal, extra...)
}

// newClient — клиент Kafka принципала principal по параметрам шины.
func newClient(o Options, principal string, extra ...kgo.Opt) (*kgo.Client, error) {
	opts := []kgo.Opt{
		kgo.SeedBrokers(o.Brokers...),
		kgo.ClientID("alveola." + principal),
	}
	if o.TLS != nil {
		opts = append(opts, kgo.DialTLSConfig(o.TLS.Clone()))
	}
	if creds := o.Credentials; creds != nil {
		opts = append(opts, kgo.SASL(scram.Sha512(func(ctx context.Context) (scram.Auth, error) {
			pass, err := creds(ctx, principal)
			return scram.Auth{User: principal, Pass: pass}, err
		})))
	}
	if o.AutoCreateTopics {
		opts = append(opts, kgo.AllowAutoTopicCreation())
	}
	opts = append(opts, o.ClientOptions...)
	opts = append(opts, extra...)
	cl, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("msgbus/kafka: клиент %s: %w", principal, err)
	}
	return cl, nil
}

// fail сообщает Run об отказе, при котором шина не может работать.
func (b *Bus) fail(err error) {
	select {
	case b.fatal <- err:
	default: // первая ошибка уже передана
	}
}

// authError — отказ брокера в правах или аутентификации: дефект
// развёртывания (манифест принципалов, пароль), а не временное состояние.
func authError(err error) bool {
	for _, e := range []error{
		kerr.TopicAuthorizationFailed, kerr.GroupAuthorizationFailed, kerr.ClusterAuthorizationFailed,
		kerr.TransactionalIDAuthorizationFailed, kerr.SaslAuthenticationFailed,
	} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// cleanupLoop раз в CleanupInterval удаляет завершённые доставки старше
// срока хранения и неразобранные сообщения старше 14 суток (И-7). Очистка
// идемпотентна, поэтому выполняется на каждой реплике, без выбора лидера.
func (b *Bus) cleanupLoop(ctx context.Context) error {
	t := time.NewTicker(b.opts.CleanupInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if err := b.cleanup(ctx); err != nil && ctx.Err() == nil {
			b.logger.WarnContext(ctx, "очистка журнала доставок шины", "err", err)
		}
	}
}

func (b *Bus) cleanup(ctx context.Context) error {
	err := b.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			DELETE FROM platform.bus_deliveries
			WHERE status <> 'PENDING' AND finished_at < now() - make_interval(secs => $1)`,
			b.opts.Retention.Seconds())
		return err
	})
	if err != nil {
		return fmt.Errorf("msgbus/kafka: очистка журнала доставок: %w", err)
	}
	_, err = b.opts.DeadLetters.Purge(ctx)
	return err
}

// busMetrics — показатели шины: те же имя и метки, что у внутрипроцессной
// шины (alveola_msgbus_deliveries: consumer, outcome), — правила
// deploy/monitoring/prometheus/bus.rules.yaml не меняются.
//
// alveola_msgbus_unknown_enum (consumer, topic, enum) — event_unknown_enum_total
// 06-data-contracts.md, раздел 6.1, с префиксом показателей платформы
// (00-conventions.md, раздел 13): символы перечислений, неизвестные схеме
// читателя и заменённые UNKNOWN (R2.2.3).
type busMetrics struct {
	handled     metric.Int64Counter
	unknownEnum metric.Int64Counter
}

func newBusMetrics(mp metric.MeterProvider) (busMetrics, error) {
	meter := mp.Meter("alveola/internal/platform/msgbus")
	handled, err := meter.Int64Counter("alveola_msgbus_deliveries",
		metric.WithDescription("Выполнения доставок событий подписчикам по исходу: processed, retry, failed, duplicate"))
	if err != nil {
		return busMetrics{}, err
	}
	unknownEnum, err := meter.Int64Counter("alveola_msgbus_unknown_enum",
		metric.WithDescription("Символы перечислений Avro, неизвестные схеме потребителя и заменённые UNKNOWN"))
	if err != nil {
		return busMetrics{}, err
	}
	return busMetrics{handled: handled, unknownEnum: unknownEnum}, nil
}

func (busMetrics) attrs(consumer, outcome string) metric.AddOption {
	return metric.WithAttributes(attribute.String("consumer", consumer), attribute.String("outcome", outcome))
}

// Проверки на этапе компиляции.
var (
	_ msgbus.Subscriber = (*Bus)(nil)
	_ msgbus.Publisher  = (*tablePublisher)(nil)
)
