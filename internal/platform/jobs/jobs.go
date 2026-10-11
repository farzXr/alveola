package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"alveola/internal/platform/pg"
)

// Типы river, которыми пользуются модули. Псевдонимы, а не обёртки:
// работник задания — обычный river.Worker, и документация river к нему
// применима без перевода.
type (
	// JobArgs — аргументы задания; Kind() — его тип.
	JobArgs = river.JobArgs
	// Job — задание с аргументами T.
	Job[T JobArgs] = river.Job[T]
	// Worker — исполнитель заданий типа T.
	Worker[T JobArgs] = river.Worker[T]
	// WorkerDefaults — встраиваемые умолчания исполнителя.
	WorkerDefaults[T JobArgs] = river.WorkerDefaults[T]
	// InsertOpts — параметры постановки: очередь, приоритет, уникальность.
	InsertOpts = river.InsertOpts
	// UniqueOpts — уникальность задания (взаимное исключение прогонов
	// одного типа, 10k/README.md).
	UniqueOpts = river.UniqueOpts
	// PeriodicJob — периодическое задание.
	PeriodicJob = river.PeriodicJob
	// PeriodicSchedule — расписание периодического задания: момент
	// следующего запуска после текущего (R1.5.1: «раз в сутки в 05:00 по
	// Москве» — internal/scheduler/domain.Daily).
	PeriodicSchedule = river.PeriodicSchedule
)

// Очереди. Имя очереди задаёт пул воркеров, а не порядок выборки:
// критичное задание выполняется своими воркерами, даже когда все воркеры
// очереди по умолчанию заняты долгими заданиями.
const (
	// QueueCritical — задания, задержка которых видна пользователю или
	// влияет на SLO (напоминание о тревоге, R0.7.4).
	QueueCritical = "critical"
	// QueueDefault — остальные (очистка, пересчёт, выгрузка).
	QueueDefault = river.QueueDefault
)

// Config — параметры клиента очереди одной схемы.
type Config struct {
	// Schema — схема таблиц river модуля-владельца (scheduler, rules).
	// Таблицы создаёт Go-миграция (migrations/postgres/river.go).
	Schema string
	// CriticalWorkers — воркеров очереди critical (10).
	CriticalWorkers int
	// DefaultWorkers — воркеров очереди default (5).
	DefaultWorkers int
	// FetchPollInterval — период опроса очереди (1 с, умолчание river).
	FetchPollInterval time.Duration
	// Logger — журнал; по умолчанию slog.Default().
	Logger *slog.Logger
}

// schemaName — допустимое имя схемы (как у outbox.Table).
var schemaName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// Enqueuer — постановка задания в транзакции доменного изменения
// (10k/01-job-queue-client.puml). Метода без транзакции нет: задание,
// поставленное отдельно от изменения, — то окно, в котором «запрос на
// удаление данных создан, а задание не поставлено».
type Enqueuer interface {
	Enqueue(ctx context.Context, tx pgx.Tx, args JobArgs, opts *InsertOpts) error
	EnqueueAt(ctx context.Context, tx pgx.Tx, args JobArgs, at time.Time) error
}

// Client — клиент очереди заданий одной схемы. Исполнители и
// периодические задания регистрируются до Run.
type Client struct {
	river   *river.Client[pgx.Tx]
	workers *river.Workers

	mu      sync.Mutex
	running bool
}

// ErrStarted — регистрация после запуска клиента.
var ErrStarted = errors.New("jobs: клиент уже запущен; исполнители и периодические задания регистрируются до Run")

// New создаёт клиент очереди схемы cfg.Schema поверх пула приложения.
func New(pool *pg.Pool, cfg Config) (*Client, error) {
	if !schemaName.MatchString(cfg.Schema) {
		return nil, fmt.Errorf("jobs: недопустимое имя схемы %q", cfg.Schema)
	}
	if cfg.CriticalWorkers <= 0 {
		cfg.CriticalWorkers = 10
	}
	if cfg.DefaultWorkers <= 0 {
		cfg.DefaultWorkers = 5
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	workers := river.NewWorkers()
	client, err := river.NewClient(pool.RiverDriver(), &river.Config{
		Schema: cfg.Schema,
		Queues: map[string]river.QueueConfig{
			QueueCritical: {MaxWorkers: cfg.CriticalWorkers},
			QueueDefault:  {MaxWorkers: cfg.DefaultWorkers},
		},
		Workers:           workers,
		FetchPollInterval: cfg.FetchPollInterval,
		Logger:            cfg.Logger,
		// Переиндексация river требует владения индексами, а клиент
		// работает пользователем приложения: выключена.
		ReindexerIndexNames: []string{},
	})
	if err != nil {
		return nil, fmt.Errorf("jobs: клиент river схемы %s: %w", cfg.Schema, err)
	}
	return &Client{river: client, workers: workers}, nil
}

// NewInsertOnly — клиент только для постановки заданий схемы schema:
// без исполнителей и очередей (служебные подкоманды ставят задание, а
// исполняет его процесс serve). river не сверяет тип задания с набором
// исполнителей — набора нет; Register и Run такому клиенту недоступны.
func NewInsertOnly(pool *pg.Pool, schema string) (*Client, error) {
	if !schemaName.MatchString(schema) {
		return nil, fmt.Errorf("jobs: недопустимое имя схемы %q", schema)
	}
	client, err := river.NewClient(pool.RiverDriver(), &river.Config{Schema: schema})
	if err != nil {
		return nil, fmt.Errorf("jobs: клиент постановки river схемы %s: %w", schema, err)
	}
	return &Client{river: client}, nil
}

// ErrInsertOnly — регистрация исполнителя у клиента только для постановки.
var ErrInsertOnly = errors.New("jobs: клиент только для постановки заданий")

// Register регистрирует исполнитель заданий типа T. Функция, а не метод:
// у методов Go нет параметров типа.
func Register[T JobArgs](c *Client, w Worker[T]) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		return ErrStarted
	}
	if c.workers == nil {
		return ErrInsertOnly
	}
	return river.AddWorkerSafely(c.workers, w)
}

// Periodic регистрирует периодическое задание. Его ставит только лидер
// — один клиент схемы из всех реплик (river выбирает лидера сам, по
// таблице river_leader схемы).
func (c *Client) Periodic(j *PeriodicJob) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		return ErrStarted
	}
	c.river.PeriodicJobs().Add(j)
	return nil
}

// Every — периодическое задание с интервалом interval. id — устойчивый
// идентификатор (river сохраняет по нему расписание между перезапусками
// лидера). Задание уникально в пределах интервала (UniqueOpts.ByPeriod):
// при смене лидера, когда прежний ещё не узнал об этом, второе задание
// того же периода не ставится.
func Every(interval time.Duration, id string, args func() JobArgs) *PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(interval),
		func() (JobArgs, *InsertOpts) {
			return args(), &InsertOpts{UniqueOpts: UniqueOpts{ByPeriod: interval}}
		},
		&river.PeriodicJobOpts{ID: id, RunOnStart: true})
}

// Scheduled — периодическое задание по расписанию schedule (R1.5.1). id
// — устойчивый идентификатор, как у Every; unique — окно уникальности
// (период расписания): второе задание того же окна при смене лидера не
// ставится. Первый запуск — по расписанию, а не при старте лидера:
// суточное задание окна обслуживания не должно выполняться при каждом
// выкате.
func Scheduled(schedule PeriodicSchedule, unique time.Duration, id string, args func() JobArgs) *PeriodicJob {
	return river.NewPeriodicJob(schedule,
		func() (JobArgs, *InsertOpts) {
			return args(), &InsertOpts{UniqueOpts: UniqueOpts{ByPeriod: unique}}
		},
		&river.PeriodicJobOpts{ID: id})
}

// Snooze — ответ исполнителя «повторить через d, не считая попытки»
// (river.JobSnooze): задание ждёт условия, а не отказало (R1.5.3: шаг
// саги ждёт, пока стихнет приём показаний отвязанных устройств).
func Snooze(d time.Duration) error { return river.JobSnooze(d) }

// Enqueue ставит задание в транзакции tx. opts == nil — очередь default.
func (c *Client) Enqueue(ctx context.Context, tx pgx.Tx, args JobArgs, opts *InsertOpts) error {
	if _, err := c.river.InsertTx(ctx, tx, args, opts); err != nil {
		return fmt.Errorf("jobs: постановка задания %s: %w", args.Kind(), err)
	}
	return nil
}

// EnqueueAt ставит задание, которое выполнится не раньше at.
func (c *Client) EnqueueAt(ctx context.Context, tx pgx.Tx, args JobArgs, at time.Time) error {
	return c.Enqueue(ctx, tx, args, &InsertOpts{ScheduledAt: at})
}

// CompleteTx завершает выполняемое задание job в транзакции tx — той
// же, что и его доменный эффект (river.JobCompleteTx; 10c/11, workFlow,
// шаг 6). Без этого отказ между фиксацией эффекта и отметкой river о
// завершении даёт повторное выполнение задания — например, второе
// напоминание с тем же номером повтора (R0.7.4). Вызывается только из
// исполнителя задания: клиент river берётся из контекста Work.
func CompleteTx[T JobArgs](ctx context.Context, tx pgx.Tx, job *Job[T]) error {
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return fmt.Errorf("jobs: завершение задания %s в транзакции: %w", job.Kind, err)
	}
	return nil
}

// CancelByArg отменяет в транзакции tx ещё не начатые задания типа kind
// (available, scheduled, retryable, pending), у которых аргумент key
// равен value (args ->> key), и возвращает число отменённых. Выполняемое
// задание не трогается: его корректность обеспечивает исполнитель (у
// напоминания — проверка состояния тревоги под блокировкой строки,
// 10c/11, cancelSemantics). Отмена в транзакции доменного изменения:
// откат изменения откатывает и отмену (R0.7.5, подтверждение тревоги).
func (c *Client) CancelByArg(ctx context.Context, tx pgx.Tx, kind, key, value string) (int, error) {
	params := river.NewJobListParams().Kinds(kind).
		States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable,
			rivertype.JobStatePending).
		Where("args ->> @arg_key = @arg_value", river.NamedArgs{"arg_key": key, "arg_value": value}).
		First(10000)
	res, err := c.river.JobListTx(ctx, tx, params)
	if err != nil {
		return 0, fmt.Errorf("jobs: поиск заданий %s для отмены: %w", kind, err)
	}
	for _, j := range res.Jobs {
		if _, err := c.river.JobCancelTx(ctx, tx, j.ID); err != nil {
			return 0, fmt.Errorf("jobs: отмена задания %s %d: %w", kind, j.ID, err)
		}
	}
	return len(res.Jobs), nil
}

// Run выполняет задания до отмены ctx, затем останавливается мягко:
// новые задания не берутся, выполняемые завершаются (не дольше
// stopTimeout, затем их контекст отменяется). river получает контекст без
// отмены: отмена контекста Start — жёсткая остановка.
func (c *Client) Run(ctx context.Context) error {
	c.mu.Lock()
	c.running = true
	c.mu.Unlock()
	if err := c.river.Start(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("jobs: запуск river: %w", err)
	}
	<-ctx.Done()

	soft, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	if err := c.river.Stop(soft); err == nil {
		return nil
	}
	hard, cancelHard := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancelHard()
	if err := c.river.StopAndCancel(hard); err != nil {
		return fmt.Errorf("jobs: остановка river: %w", err)
	}
	return nil
}

// stopTimeout — сколько ждать выполняемых заданий при остановке. Меньше
// http.shutdown_timeout и terminationGracePeriodSeconds пода. Долгие
// задания (выгрузка, удаление данных) обязаны быть возобновляемыми: их
// прерывание при выкате — штатная ситуация (10k/README.md).
const stopTimeout = 10 * time.Second

// Проверка на этапе компиляции.
var _ Enqueuer = (*Client)(nil)
