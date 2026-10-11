// Package report — отчёт о прогонах заданий планировщика (C4 L4
// 10k/09-execution-reporter.puml): счётчик исходов, длительность и —
// главное — время последнего успешного прогона каждого периодического
// задания.
//
// Отсутствие прогона — такой же отказ, как его провал (10k/09,
// absenceIsAlert): счётчик отказов молчаливо пропущенного задания
// остаётся нулём, и обнаружить пропуск можно только по времени с
// последнего успеха. Поэтому время берётся из истории прогонов в базе
// (scheduler.scheduler_runs), а не из памяти процесса: перезапуск пода и
// смена лидера его не сбрасывают, и любая реплика отдаёт одно значение.
package report

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/platform/clock"
	"alveola/internal/scheduler/domain"
)

// Имена метрик (00-conventions.md, раздел 13). Метка task — имя задания
// из перечня определений (ограниченный набор), без организаций и заявок.
// Не job: метку job Prometheus присваивает цели сбора, и одноимённая метка
// приложения переименовалась бы в exported_job.
const (
	RunsMetric        = "alveola_scheduler_runs_total"
	DurationMetric    = "alveola_scheduler_run_duration_seconds"
	LastSuccessMetric = "alveola_scheduler_last_success_timestamp_seconds"
	PeriodMetric      = "alveola_scheduler_job_period_seconds"
)

// Summary — сводка прогонов одного задания по таблице прогонов.
type Summary struct {
	// LastSuccess — завершение последнего успешного прогона; нулевое —
	// успешных не было.
	LastSuccess time.Time
	// FirstStarted — начало самого раннего прогона; нулевое — прогонов не
	// было.
	FirstStarted time.Time
}

// RunReader — чтение сводки прогонов по именам периодических заданий
// (у периодического задания область ограждения совпадает с именем).
type RunReader interface {
	Summaries(ctx context.Context, keys []string) (map[string]Summary, error)
}

// Job — периодическое задание, за прогонами которого следит отчёт.
type Job struct {
	Name   string
	Period time.Duration
}

// Reporter — метрики прогонов (lease.Observer) и наблюдаемые показатели
// периодических заданий.
type Reporter struct {
	runs     metric.Int64Counter
	duration metric.Float64Histogram
	started  time.Time
	logger   *slog.Logger
}

// New регистрирует метрики. Для заданий jobs наблюдаются время последнего
// успеха и период: правило AL-SCHED-MISS сравнивает их
// (deploy/monitoring/prometheus/scheduler.rules.yaml). Задание без единого
// успешного прогона отдаёт момент первого прогона, а без прогонов вовсе —
// момент запуска процесса: «никогда не выполнялось» тоже обязано
// превратиться в оповещение, а не в отсутствие ряда.
func New(reader RunReader, jobs []Job, clk clock.Clock, mp metric.MeterProvider, logger *slog.Logger) (*Reporter, error) {
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	if logger == nil {
		logger = slog.Default()
	}
	meter := mp.Meter("alveola/internal/scheduler")
	runs, err := meter.Int64Counter(RunsMetric,
		metric.WithDescription("Прогоны заданий планировщика по исходу: SUCCEEDED, FAILED"))
	if err != nil {
		return nil, err
	}
	duration, err := meter.Float64Histogram(DurationMetric, metric.WithUnit("s"),
		metric.WithDescription("Длительность прогона задания планировщика"),
		metric.WithExplicitBucketBoundaries(0.1, 0.5, 1, 5, 15, 60, 300, 900, 1800, 3600))
	if err != nil {
		return nil, err
	}
	r := &Reporter{runs: runs, duration: duration, started: clk.Now(), logger: logger}
	if len(jobs) == 0 {
		return r, nil
	}
	last, err := meter.Float64ObservableGauge(LastSuccessMetric, metric.WithUnit("s"),
		metric.WithDescription("Unix-время завершения последнего успешного прогона периодического задания"))
	if err != nil {
		return nil, err
	}
	period, err := meter.Float64ObservableGauge(PeriodMetric, metric.WithUnit("s"),
		metric.WithDescription("Период периодического задания по расписанию"))
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(jobs))
	for _, j := range jobs {
		keys = append(keys, j.Name)
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		sums, err := reader.Summaries(ctx, keys)
		if err != nil {
			// Время последнего успеха пропадает, а период остаётся: правило
			// оповещения считает задание с периодом, но без времени успеха,
			// пропущенным — отчёт, который не читается, не отличить от
			// неработающего планировщика.
			r.logger.WarnContext(ctx, "сводка прогонов планировщика не прочитана", "err", err)
		}
		for _, j := range jobs {
			attrs := metric.WithAttributes(attribute.String("task", j.Name))
			o.ObserveFloat64(period, j.Period.Seconds(), attrs)
			if err == nil {
				o.ObserveFloat64(last, float64(r.baseline(sums[j.Name]).Unix()), attrs)
			}
		}
		return nil
	}, last, period)
	if err != nil {
		return nil, fmt.Errorf("scheduler: показатели прогонов: %w", err)
	}
	return r, nil
}

// baseline — от какого момента отсчитывается пропуск задания.
func (r *Reporter) baseline(s Summary) time.Time {
	switch {
	case !s.LastSuccess.IsZero():
		return s.LastSuccess
	case !s.FirstStarted.IsZero():
		return s.FirstStarted
	default:
		return r.started
	}
}

// Observe — исход и длительность прогона (lease.Observer).
func (r *Reporter) Observe(ctx context.Context, job string, outcome domain.Outcome, d time.Duration) {
	attrs := metric.WithAttributes(attribute.String("task", job))
	r.runs.Add(ctx, 1, metric.WithAttributes(attribute.String("task", job), attribute.String("outcome", string(outcome))))
	r.duration.Record(ctx, d.Seconds(), attrs)
	if outcome != domain.OutcomeSucceeded {
		r.logger.WarnContext(ctx, "прогон задания планировщика завершился отказом", "job", job, "duration", d)
	}
}
