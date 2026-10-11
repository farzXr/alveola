package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Check — одна сверка желаемого состояния с фактическим
// (transactional-outbox.puml, «Реконсиляция»). Run сравнивает источник
// истины (таблицы PostgreSQL) с состоянием получателя, для каждого
// расхождения пишет исправляющую запись через Writer.Enqueue в
// собственной транзакции и возвращает число расхождений.
//
// Run обязана быть идемпотентной: исправление выражается желаемым
// состоянием (запись отношения, которое должно быть, удаление того,
// которого быть не должно), а не приращением, поэтому две реплики,
// выполнившие сверку одновременно, дают тот же итог.
type Check struct {
	// Name — имя сверки: значение метки check метрики расхождений
	// (например, authz_relation — сверка отношений движка авторизации, R1).
	Name string
	Run  func(ctx context.Context) (drift int, err error)
}

// Reconciler периодически выполняет сверки. Без него правило «отношение
// есть в движке, но нет в источнике истины → доступ не предоставляется»
// ничем не обеспечено (transactional-outbox.puml): outbox гарантирует
// доставку записанного, но не защищает от расхождения, внесённого мимо
// него (ручное вмешательство, потеря хранилища получателя).
//
// Сверки регистрирует модуль-владелец данных. На R0 получатель у outbox
// один — внутрипроцессная шина, состояние которой и есть сама таблица, —
// и сверять нечего; первая сверка (отношения движка авторизации,
// authz_relation) появляется на R1 вместе с движком.
type Reconciler struct {
	checks   []Check
	interval time.Duration
	logger   *slog.Logger
	drift    metric.Int64Counter
}

// ReconcilerOptions — параметры сверщика.
type ReconcilerOptions struct {
	// Interval — период сверки (15 мин, transactional-outbox.puml).
	Interval time.Duration
	// Logger — журнал; по умолчанию slog.Default().
	Logger *slog.Logger
	// MeterProvider — метрики; по умолчанию глобальный провайдер.
	MeterProvider metric.MeterProvider
}

// NewReconciler возвращает сверщик с перечнем сверок.
func NewReconciler(opts ReconcilerOptions, checks ...Check) (*Reconciler, error) {
	if opts.Interval <= 0 {
		opts.Interval = 15 * time.Minute
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.MeterProvider == nil {
		opts.MeterProvider = otelapi.GetMeterProvider()
	}
	for _, c := range checks {
		if c.Name == "" || c.Run == nil {
			return nil, errors.New("outbox: у сверки обязательны имя и функция")
		}
	}
	// Ненулевой прирост счётчика — алерт расхождения (AUTHZ-DRIFT для
	// check="authz_relation", 07-slo-catalog.md).
	drift, err := opts.MeterProvider.Meter("alveola/internal/platform/outbox").Int64Counter(
		"alveola_outbox_drift",
		metric.WithDescription("Расхождения желаемого и фактического состояния, найденные сверкой"))
	if err != nil {
		return nil, err
	}
	return &Reconciler{checks: checks, interval: opts.Interval, logger: opts.Logger, drift: drift}, nil
}

// RunOnce выполняет все сверки один раз и возвращает суммарное число
// расхождений. Отказ одной сверки не отменяет остальные.
func (r *Reconciler) RunOnce(ctx context.Context) (int, error) {
	total := 0
	var errs []error
	for _, c := range r.checks {
		n, err := c.Run(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("сверка %s: %w", c.Name, err))
			continue
		}
		if n > 0 {
			r.drift.Add(ctx, int64(n), metric.WithAttributes(attribute.String("check", c.Name)))
			r.logger.WarnContext(ctx, "сверка нашла расхождения и записала исправления",
				"check", c.Name, "drift", n)
		}
		total += n
	}
	return total, errors.Join(errs...)
}

// Run выполняет сверки с периодом Interval до отмены ctx. Первая сверка
// — через Interval после старта: сразу после выката расхождений, не
// бывших до него, не появляется, а одновременный старт всех реплик не
// должен давать всплеск запросов.
func (r *Reconciler) Run(ctx context.Context) error {
	if len(r.checks) == 0 {
		<-ctx.Done()
		return nil
	}
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if _, err := r.RunOnce(ctx); err != nil && ctx.Err() == nil {
				r.logger.ErrorContext(ctx, "сверка outbox", "err", err)
			}
		}
	}
}
