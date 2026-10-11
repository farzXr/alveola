package main

import (
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	schedulerjobs "alveola/internal/scheduler/adapter/jobs"
	schedulerrepo "alveola/internal/scheduler/adapter/repo"
	"alveola/internal/scheduler/app/cleanup"
	"alveola/internal/scheduler/app/lease"
	"alveola/internal/scheduler/app/report"
)

// Провайдеры модуля Scheduler (R1.5.1) — в своём файле: провайдеры
// заданий планировщика дополняют задачи этапа R1.5, и правки не
// пересекаются с провайдерами других модулей в providers.go.

// SchedulerJobs — очередь заданий модуля Scheduler в схеме scheduler
// (R1.5.1): периодические задания ставит лидер river — одна реплика из
// всех (решение Р-2; Kubernetes Lease — при выделении планировщика в
// отдельный Deployment, R2.5.6).
type SchedulerJobs struct{ *jobs.Client }

// newSchedulerJobs собирает очередь планировщика: ограждение прогонов
// номером из scheduler.scheduler_runs (10k/02), отчёт о прогонах с
// метриками времени последнего успеха (10k/09, AL-SCHED-MISS),
// периодические задания (10k/03) — перечень проверяется здесь, при
// запуске: опечатка в расписании — отказ запуска, а не задание, которое
// молча не выполняется.
func newSchedulerJobs(cfg config.Config, pool *pg.Pool, clk clock.Clock, tel *otel.Telemetry) (*SchedulerJobs, error) {
	defs := schedulerjobs.Definitions()
	if err := defs.Validate(); err != nil {
		return nil, err
	}
	runs := schedulerrepo.NewRuns(pool)
	reporter, err := report.New(runs, defs.Jobs(), clk, tel.MeterProvider, tel.Logger)
	if err != nil {
		return nil, err
	}
	c, err := jobs.New(pool, jobs.Config{Schema: "scheduler", Logger: tel.Logger})
	if err != nil {
		return nil, err
	}
	guard := lease.New(runs, cfg.App.InstanceID, clk, reporter)
	if err := schedulerjobs.Register(c, defs, schedulerjobs.Deps{
		Guard:   guard,
		Cleanup: cleanup.New(schedulerrepo.NewOutboxPurger(pool), nil, clk),
		Logger:  tel.Logger,
	}); err != nil {
		return nil, err
	}
	return &SchedulerJobs{c}, nil
}
