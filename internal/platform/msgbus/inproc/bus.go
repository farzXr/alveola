// Package inproc — внутрипроцессная реализация шины msgbus для R0–R1
// (решение ОВ-2; 13a-technology-stack.md, раздел 13: «Kafka → таблица
// OUTBOX и очередь river в PostgreSQL»).
//
// Путь события:
//
//  1. модуль публикует событие (Publisher.Publish) — outbox.Writer
//     записывает его в <схема>.outbox в транзакции доменного изменения;
//  2. outbox.Publisher этой таблицы после фиксации передаёт пакет шине
//     (Bus реализует outbox.Sink);
//  3. шина в одной транзакции записывает доставку в
//     platform.bus_deliveries и ставит задание river на каждого
//     подписчика топика;
//  4. воркер river вызывает обработчик подписчика и отмечает исход.
//
// Порядок в пределах ключа партиционирования у каждого подписчика.
// Очередь river задания одного ключа не упорядочивает: при нескольких
// воркерах вторая запись устройства обработалась бы параллельно с первой
// или раньше неё (повтор после ошибки). Поэтому доступно для выполнения
// только задание «головы» ключа: задание следующего события ставится в
// состоянии pending и становится доступным (JobRetryTx), когда доставка
// предыдущего завершена. Обработчик, вернувший ошибку, задерживает
// следующие события своего ключа до успеха — так же, как пауза партиции
// Kafka (06-data-contracts.md, раздел 3.8), — и не задерживает остальные
// ключи.
//
// Идемпотентность по event_id. Публикатор outbox после падения передаёт
// событие повторно; первичный ключ (consumer, event_id) журнала доставок
// отсекает повтор, и второе задание не создаётся. Повторное выполнение
// задания (river: at-least-once) видит завершённую доставку и обработчик
// не вызывает.
package inproc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
)

// Schema — схема таблиц очереди river шины (Go-миграция
// 0020902_platform_river.go, migrations/postgres/river.go). Шина —
// инфраструктура платформы, а не модуля, поэтому её очередь — в схеме
// platform; у Scheduler и Monitoring & Rules свои экземпляры river в
// своих схемах (13a-technology-stack.md, раздел 5; platform/jobs).
const Schema = "platform"

// Options — параметры шины. Нулевые значения заменяются умолчаниями.
type Options struct {
	// DeadLetters — очередь неразобранных сообщений (R0.2.10):
	// обязательна. Сюда уходит событие, обработка которого отказала из-за
	// дефекта данных, и событие, попытки обработки которого исчерпаны;
	// её же периодическое задание шины очищает по сроку хранения.
	DeadLetters *msgbus.FailedMessages
	// MaxWorkers — одновременно выполняемых обработчиков (10).
	MaxWorkers int
	// MaxAttempts — попыток обработки события до признания отказа (25,
	// умолчание river: при отсрочке attempt⁴ секунд это около трёх недель).
	MaxAttempts int
	// RetryPolicy — отсрочка повтора после ошибки обработчика; nil —
	// политика river по умолчанию (экспонента с разбросом).
	RetryPolicy river.ClientRetryPolicy
	// Retention — срок хранения завершённых доставок (7 суток): в
	// пределах него повтор события отсекается по event_id.
	Retention time.Duration
	// FetchPollInterval — период опроса очереди river (250 мс). Задание
	// следующего события ключа открывается обновлением строки без
	// уведомления LISTEN/NOTIFY, и воркер узнаёт о нём при ближайшем
	// опросе: период ограничивает задержку каждого следующего события
	// одного устройства. Не меньше 100 мс (FetchCooldown river).
	FetchPollInterval time.Duration
	// Outbox — параметры публикаторов outbox, которые запускает шина.
	Outbox outbox.PublisherOptions
	// Logger — журнал; по умолчанию slog.Default().
	Logger *slog.Logger
	// MeterProvider — метрики; по умолчанию глобальный провайдер.
	MeterProvider metric.MeterProvider
}

func (o Options) withDefaults() Options {
	if o.MaxWorkers <= 0 {
		o.MaxWorkers = 10
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = river.MaxAttemptsDefault
	}
	if o.Retention <= 0 {
		o.Retention = 7 * 24 * time.Hour
	}
	if o.FetchPollInterval <= 0 {
		o.FetchPollInterval = 250 * time.Millisecond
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

// Bus — внутрипроцессная шина. Реализует msgbus.Subscriber и
// outbox.Sink; публикатор для модуля выдаёт Publisher.
type Bus struct {
	pool   *pg.Pool
	clock  clock.Clock
	opts   Options
	river  *river.Client[pgx.Tx]
	m      busMetrics
	logger *slog.Logger

	mu         sync.RWMutex
	running    bool
	consumers  map[string]msgbus.Subscription   // по имени потребителя
	byTopic    map[string][]msgbus.Subscription // по топику
	publishers map[outbox.Table]*tablePublisher
}

// New создаёт шину поверх пула приложения. Подписки и публикаторы
// регистрируются до Run.
func New(pool *pg.Pool, clk clock.Clock, opts Options) (*Bus, error) {
	opts = opts.withDefaults()
	if opts.DeadLetters == nil {
		return nil, errors.New("msgbus: шина без очереди неразобранных сообщений не создаётся (NFR-REL-2)")
	}
	b := &Bus{
		pool:       pool,
		clock:      clk,
		opts:       opts,
		logger:     opts.Logger,
		consumers:  map[string]msgbus.Subscription{},
		byTopic:    map[string][]msgbus.Subscription{},
		publishers: map[outbox.Table]*tablePublisher{},
	}
	m, err := newBusMetrics(opts.MeterProvider)
	if err != nil {
		return nil, err
	}
	b.m = m

	workers := river.NewWorkers()
	river.AddWorker(workers, &deliveryWorker{bus: b})
	river.AddWorker(workers, &cleanupWorker{bus: b})

	client, err := river.NewClient(pool.RiverDriver(), &river.Config{
		Schema:            Schema,
		Queues:            map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: opts.MaxWorkers}},
		Workers:           workers,
		MaxAttempts:       opts.MaxAttempts,
		RetryPolicy:       opts.RetryPolicy,
		FetchPollInterval: opts.FetchPollInterval,
		PeriodicJobs: []*river.PeriodicJob{
			// Задание вставляет только лидер (river выбирает его сам по
			// таблице river_leader), поэтому при нескольких репликах
			// очистка журнала доставок и очереди неразобранных
			// выполняется один раз за период.
			river.NewPeriodicJob(river.PeriodicInterval(time.Hour),
				func() (river.JobArgs, *river.InsertOpts) { return cleanupArgs{}, nil },
				&river.PeriodicJobOpts{ID: "msgbus.cleanup"}),
		},
		Logger: opts.Logger,
		// Переиндексация river требует владения индексами, а клиент
		// работает пользователем приложения. Пустой перечень (не nil)
		// выключает её; обслуживание индексов — autovacuum.
		ReindexerIndexNames: []string{},
	})
	if err != nil {
		return nil, fmt.Errorf("msgbus: клиент river: %w", err)
	}
	b.river = client
	return b, nil
}

// ErrStarted — регистрация после запуска шины.
var ErrStarted = errors.New("msgbus: шина уже запущена; подписки и публикаторы регистрируются до Run")

// Subscribe регистрирует подписку (msgbus.Subscriber).
func (b *Bus) Subscribe(s msgbus.Subscription) error {
	if err := s.Validate(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running {
		return ErrStarted
	}
	if _, ok := b.consumers[s.Consumer]; ok {
		return fmt.Errorf("%w: %s", msgbus.ErrDuplicateConsumer, s.Consumer)
	}
	b.consumers[s.Consumer] = s
	b.byTopic[s.Topic] = append(b.byTopic[s.Topic], s)
	return nil
}

// DeadLetters — очередь неразобранных шины: таблица из Options.
func (b *Bus) DeadLetters() msgbus.DeadLetterSink { return b.opts.DeadLetters }

// Publisher возвращает публикатор модуля, пишущий в outbox схемы t, и
// регистрирует публикатор outbox этой таблицы, передающий события шине.
// Повторный вызов для той же таблицы возвращает тот же публикатор.
func (b *Bus) Publisher(t outbox.Table) (msgbus.Publisher, error) {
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
	// Шина берёт из таблицы только доменные события: записи RELATION той же
	// таблицы (tenants, devices) публикует в движок авторизации отдельный
	// процесс (alveola outbox-publisher, R1.3.2).
	opts := b.opts.Outbox
	opts.Kinds = []outbox.Kind{outbox.KindDomainEvent}
	relay, err := outbox.NewPublisher(b.pool, t, b, opts)
	if err != nil {
		return nil, err
	}
	p := &tablePublisher{writer: w, relay: relay}
	b.publishers[t] = p
	return p, nil
}

// OutboxPublisher возвращает публикатор, который только записывает
// события в исходящую таблицу t, — без передачи шине. Для служебных
// подкоманд, выполняемых отдельным процессом (alveola device register,
// R0.3.2): поднимать в них шину с очередью river незачем, а записи
// outbox передаёт подписчикам публикатор той же таблицы в процессе serve
// (Bus.Publisher регистрирует его, Run запускает). Порядок и
// идемпотентность те же: запись в той же транзакции, ключ и seq задаёт
// outbox.Writer.
func OutboxPublisher(t outbox.Table, clk clock.Clock) (msgbus.Publisher, error) {
	w, err := outbox.NewWriter(t, clk)
	if err != nil {
		return nil, err
	}
	return &tablePublisher{writer: w}, nil
}

// Run запускает очередь river и публикаторы outbox и работает до отмены
// ctx, затем останавливает их мягко: river перестаёт брать задания и
// дожидается выполняемых обработчиков (не дольше stopTimeout, затем
// отменяет их контекст). Незавершённое задание будет выполнено повторно
// после перезапуска.
//
// river получает контекст без отмены: отмена контекста, переданного
// river.Client.Start, — это жёсткая остановка с отменой контекстов
// выполняемых обработчиков, а мягкая — Stop.
func (b *Bus) Run(ctx context.Context) error {
	b.mu.Lock()
	b.running = true
	relays := make([]*outbox.Publisher, 0, len(b.publishers))
	for _, p := range b.publishers {
		relays = append(relays, p.relay)
	}
	b.mu.Unlock()

	if err := b.river.Start(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("msgbus: запуск river: %w", err)
	}
	g, gctx := errgroup.WithContext(ctx)
	for _, r := range relays {
		g.Go(func() error { return r.Run(gctx) })
	}
	<-gctx.Done()
	relayErr := g.Wait()
	return errors.Join(relayErr, stopRiver(ctx, b.river))
}

// stopRiver останавливает клиент river: мягко, а по истечении
// stopTimeout — с отменой контекстов выполняемых заданий.
func stopRiver(ctx context.Context, c *river.Client[pgx.Tx]) error {
	soft, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	if err := c.Stop(soft); err == nil {
		return nil
	}
	hard, cancelHard := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancelHard()
	if err := c.StopAndCancel(hard); err != nil {
		return fmt.Errorf("msgbus: остановка river: %w", err)
	}
	return nil
}

// stopTimeout — сколько ждать выполняемых обработчиков при остановке.
// Меньше http.shutdown_timeout (20 с) и terminationGracePeriodSeconds пода.
const stopTimeout = 10 * time.Second

func (b *Bus) subscription(consumer string) (msgbus.Subscription, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	s, ok := b.consumers[consumer]
	return s, ok
}

func (b *Bus) subscribers(topic string) []msgbus.Subscription {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.byTopic[topic]
}

// tablePublisher — msgbus.Publisher модуля поверх outbox.Writer его схемы.
// relay — публикатор outbox этой таблицы; nil у OutboxPublisher.
type tablePublisher struct {
	writer *outbox.Writer
	relay  *outbox.Publisher
}

// Publish записывает событие в outbox в транзакции tx.
func (p *tablePublisher) Publish(ctx context.Context, tx pgx.Tx, e msgbus.Event) error {
	_, err := p.writer.Enqueue(ctx, tx, outbox.Message{
		ID:          e.ID,
		TenantID:    e.TenantID,
		Key:         e.Key,
		Kind:        outbox.KindDomainEvent,
		Topic:       e.Topic,
		EventType:   e.Type,
		Payload:     e.Payload,
		Traceparent: e.Traceparent,
		CreatedAt:   e.OccurredAt,
	})
	return err
}

// Проверки на этапе компиляции.
var (
	_ msgbus.Subscriber = (*Bus)(nil)
	_ msgbus.Publisher  = (*tablePublisher)(nil)
	_ outbox.Sink       = (*Bus)(nil)
)
