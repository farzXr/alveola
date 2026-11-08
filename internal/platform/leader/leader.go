// Package leader — выбор активной реплики через Kubernetes Lease
// (coordination.k8s.io/v1; R2.5.6, сверка R0.10.6 G1-77): фоновый
// компонент работает только в реплике, которая держит аренду, остальные
// ждут её истечения. Планировщик (cmd/scheduler) запускает так очередь
// заданий: периодические задания ставит и исполняет одна реплика из всех,
// а не каждая реплика, у которой river выиграл выбор лидера.
//
// Аренда — одно из трёх средств однократности (10k/README.md): она выбирает
// активную реплику, а взаимное исключение прогонов и ограждение записи —
// по-прежнему ограничения уникальности river и номер прогона
// scheduler.scheduler_runs. Поэтому короткое перекрытие двух реплик при
// потере связи с API Kubernetes (прежний лидер дорабатывает до 10 с после
// срока продления, новый уже взял аренду) не приводит к двойной записи.
package leader

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	"k8s.io/klog/v2"
)

// Metric — 1, пока процесс держит аренду, иначе 0; метка lease — имя
// аренды. Сумма по репликам больше 1 дольше срока аренды — признак
// расщепления (две реплики считают себя лидером).
const Metric = "alveola_leader"

// Сроки аренды — значения по умолчанию client-go для контроллеров
// kube-controller-manager: реплика, потерявшая API, отказывается от
// лидерства через RenewDeadline, остальные берут аренду не раньше
// LeaseDuration после последнего продления.
const (
	LeaseDuration = 15 * time.Second
	RenewDeadline = 10 * time.Second
	RetryPeriod   = 2 * time.Second
)

// Runner — компонент, работающий только у лидера: ctx отменяется при
// потере аренды и при остановке процесса; Run обязан вернуться после
// отмены, только тогда реплика снова претендует на аренду.
type Runner interface {
	Run(ctx context.Context) error
}

// Options — аренда: пространство имён и имя объекта Lease, Identity —
// держатель (имя пода, app.instance_id).
type Options struct {
	Namespace string
	Name      string
	Identity  string
	Logger    *slog.Logger
	Meter     metric.MeterProvider
	// Сроки; нулевые — LeaseDuration, RenewDeadline, RetryPeriod. Срок
	// аренды хранится в объекте Lease в целых секундах.
	LeaseDuration, RenewDeadline, RetryPeriod time.Duration
}

// Elector запускает Runner под арендой.
type Elector struct {
	client  kubernetes.Interface
	opts    Options
	work    Runner
	leading atomic.Bool
}

var klogOnce sync.Once

// InCluster — клиент API Kubernetes с токеном учётной записи пода.
func InCluster() (kubernetes.Interface, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("leader: конфигурация API Kubernetes в поде: %w", err)
	}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("leader: клиент API Kubernetes: %w", err)
	}
	return c, nil
}

// New собирает выбор лидера. Журнал client-go направляется в logger первого
// вызова: иначе klog пишет в stderr текстом мимо журнала JSON процесса.
func New(client kubernetes.Interface, opts Options, work Runner) (*Elector, error) {
	if opts.Namespace == "" || opts.Name == "" || opts.Identity == "" {
		return nil, errors.New("leader: нужны пространство имён, имя аренды и держатель")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.LeaseDuration == 0 {
		opts.LeaseDuration, opts.RenewDeadline, opts.RetryPeriod = LeaseDuration, RenewDeadline, RetryPeriod
	}
	// Журнал klog — глобальный: назначается один раз на процесс.
	klogOnce.Do(func() { klog.SetSlogLogger(opts.Logger.With("component", "leaderelection")) })
	e := &Elector{client: client, opts: opts, work: work}
	if opts.Meter != nil {
		lease := attribute.String("lease", opts.Name)
		_, err := opts.Meter.Meter("alveola/leader").Int64ObservableGauge(Metric,
			metric.WithDescription("1 — процесс держит аренду Kubernetes Lease"),
			metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
				var v int64
				if e.leading.Load() {
					v = 1
				}
				o.Observe(v, metric.WithAttributes(lease))
				return nil
			}))
		if err != nil {
			return nil, fmt.Errorf("leader: метрика %s: %w", Metric, err)
		}
	}
	return e, nil
}

// Leading — держит ли процесс аренду сейчас.
func (e *Elector) Leading() bool { return e.leading.Load() }

// Run претендует на аренду до отмены ctx: получив её, запускает Runner,
// потеряв — дожидается его возврата и претендует снова. Отказ Runner у
// лидера — отказ процесса: молча работающая реплика без заданий хуже
// перезапуска пода.
func (e *Elector) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		if err := e.term(ctx); err != nil {
			return err
		}
	}
	return nil
}

// term — один срок: ожидание аренды, работа у лидера, возврат после её
// потери или остановки.
func (e *Elector) term(ctx context.Context) error {
	// OnStartedLeading client-go запускает отдельной горутиной: она может
	// начаться уже после возврата le.Run. Срок закрывается под замком:
	// опоздавшая горутина Runner не запускает, а запущенного term дожидается.
	var (
		mu      sync.Mutex
		closed  bool
		started bool
		workErr error
		done    = make(chan struct{})
	)
	le, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock: &resourcelock.LeaseLock{
			LeaseMeta:  metav1.ObjectMeta{Namespace: e.opts.Namespace, Name: e.opts.Name},
			Client:     e.client.CoordinationV1(),
			LockConfig: resourcelock.ResourceLockConfig{Identity: e.opts.Identity},
		},
		LeaseDuration: e.opts.LeaseDuration,
		RenewDeadline: e.opts.RenewDeadline,
		RetryPeriod:   e.opts.RetryPeriod,
		// Аренда не освобождается при остановке: Runner дорабатывает
		// после отмены ctx, и преемник, взявший освобождённую аренду сразу,
		// работал бы одновременно с ним. Преемник ждёт срока аренды.
		ReleaseOnCancel: false,
		Name:            e.opts.Name,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(lctx context.Context) {
				mu.Lock()
				if closed {
					mu.Unlock()
					return
				}
				started = true
				mu.Unlock()
				defer close(done)
				e.leading.Store(true)
				e.opts.Logger.InfoContext(ctx, "аренда получена: реплика активна", "lease", e.opts.Name)
				workErr = e.work.Run(lctx)
			},
			OnStoppedLeading: func() {
				e.leading.Store(false)
			},
		},
	})
	if err != nil {
		return fmt.Errorf("leader: %w", err)
	}
	le.Run(ctx)
	mu.Lock()
	closed = true
	run := started
	mu.Unlock()
	if !run {
		return nil // аренды не было либо срок закрыт до запуска Runner
	}
	<-done
	e.leading.Store(false)
	if workErr != nil {
		return workErr
	}
	if ctx.Err() == nil {
		e.opts.Logger.WarnContext(ctx, "аренда потеряна: реплика ждёт следующего срока", "lease", e.opts.Name)
	}
	return nil
}
