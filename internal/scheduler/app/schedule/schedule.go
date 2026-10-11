// Package schedule — определения периодических заданий планировщика (C4
// L4 10k/03-schedule-definitions.puml).
//
// Периодическое задание ставит в очередь только лидер river схемы
// scheduler (platform/jobs): при двух репликах оно выполняется один раз
// за период. Kubernetes CronJob не используется (решение Р-2): он
// молча пропускает запуск при задержке предыдущего и не принимает
// заданий, приходящих в произвольный момент; аренда Kubernetes (Lease)
// появится при выделении планировщика в отдельный Deployment (R2.5.6).
package schedule

import (
	"errors"
	"fmt"
	"time"

	"alveola/internal/platform/jobs"
	"alveola/internal/scheduler/app/report"
)

// Schedule — расписание: момент следующего запуска и период для
// оповещения о пропуске (domain.Daily, domain.Every).
type Schedule interface {
	jobs.PeriodicSchedule
	Period() time.Duration
	Valid() bool
}

// Definition — периодическое задание.
type Definition struct {
	// Name — имя задания: устойчивый идентификатор расписания river
	// (сохраняется между сменами лидера), метка job метрик и область
	// ограждения прогона (lease.Job).
	Name string
	// Schedule — когда запускать.
	Schedule Schedule
	// Args — аргументы задания на каждый запуск.
	Args func() jobs.JobArgs
}

// Registry — перечень периодических заданий.
type Registry struct {
	defs []Definition
}

// Register добавляет определение.
func (r *Registry) Register(d Definition) { r.defs = append(r.defs, d) }

// Validate проверяет перечень при запуске (10k/03, validateAtStart):
// опечатка в расписании при ленивой проверке — задание, которое не
// запускается никогда, и это не отказ, а тишина.
func (r *Registry) Validate() error {
	seen := map[string]bool{}
	var errs []error
	for _, d := range r.defs {
		switch {
		case d.Name == "":
			errs = append(errs, errors.New("задание без имени"))
		case seen[d.Name]:
			errs = append(errs, fmt.Errorf("задание %s объявлено дважды", d.Name))
		case d.Schedule == nil || !d.Schedule.Valid():
			errs = append(errs, fmt.Errorf("задание %s: недопустимое расписание", d.Name))
		case d.Args == nil:
			errs = append(errs, fmt.Errorf("задание %s: нет аргументов", d.Name))
		}
		seen[d.Name] = true
	}
	if len(errs) > 0 {
		return fmt.Errorf("scheduler: перечень периодических заданий: %w", errors.Join(errs...))
	}
	return nil
}

// Install регистрирует задания в клиенте очереди (до его запуска).
// Уникальность — в пределах периода: при смене лидера, пока прежний ещё
// не узнал об этом, второе задание того же периода не ставится (10k/02).
func (r *Registry) Install(c *jobs.Client) error {
	if err := r.Validate(); err != nil {
		return err
	}
	for _, d := range r.defs {
		if err := c.Periodic(jobs.Scheduled(d.Schedule, d.Schedule.Period(), d.Name, d.Args)); err != nil {
			return err
		}
	}
	return nil
}

// Jobs — задания для отчёта о прогонах (app/report).
func (r *Registry) Jobs() []report.Job {
	out := make([]report.Job, 0, len(r.defs))
	for _, d := range r.defs {
		out = append(out, report.Job{Name: d.Name, Period: d.Schedule.Period()})
	}
	return out
}
