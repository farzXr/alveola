package domain

import (
	"errors"
	"time"
)

// Outcome — исход прогона задания (scheduler.scheduler_runs.outcome);
// значения — alveola.admin.v1.ActionOutcome без префикса, как у отчёта о
// прогоне RecordScheduledRun (admin.proto).
type Outcome string

// Исходы прогона. Прогон без исхода — выполняется либо оборван отказом
// процесса: строка остаётся, а следующий прогон того же задания получает
// больший номер и вытесняет его (ограждение, 10k/02).
const (
	OutcomeSucceeded Outcome = "SUCCEEDED"
	OutcomeFailed    Outcome = "FAILED"
)

// Stats — итог прогона для отчёта (10k/09, Run.ItemsProcessed): сколько
// единиц работы выполнено — удалённых записей, обработанных заявок.
type Stats struct {
	Items int64
}

// ErrFenced — номер прогона устарел: то же задание уже начато заново с
// большим номером (другой репликой после смены лидера либо повтором после
// отказа). Экземпляр, получивший эту ошибку, прекращает работу и не пишет
// во внешние хранилища (10k/02, fencingRule): о потере права он узнаёт из
// отказа, а не из собственного таймера.
var ErrFenced = errors.New("scheduler: прогон вытеснен более новым: ограждающий номер устарел")

// Daily — расписание «раз в сутки в hh:mm по Москве» (10k/03,
// timezoneRule): окно обслуживания объявлено клиентам в московском
// времени, а зона контейнера может смениться при переносе кластера,
// поэтому зона задаётся явно, а не берётся из окружения.
type Daily struct {
	Hour, Minute int
}

// Next — ближайший запуск строго после current (river.PeriodicSchedule).
func (d Daily) Next(current time.Time) time.Time {
	local := current.In(Moscow)
	next := time.Date(local.Year(), local.Month(), local.Day(), d.Hour, d.Minute, 0, 0, Moscow)
	if !next.After(local) {
		next = next.AddDate(0, 0, 1)
	}
	return next.UTC()
}

// Period — период расписания: сутки.
func (Daily) Period() time.Duration { return 24 * time.Hour }

// Valid — час и минута в пределах суток.
func (d Daily) Valid() bool { return d.Hour >= 0 && d.Hour < 24 && d.Minute >= 0 && d.Minute < 60 }

// Every — расписание с постоянным интервалом от предыдущего запуска.
type Every time.Duration

// Next — запуск через интервал после current.
func (e Every) Next(current time.Time) time.Time { return current.Add(time.Duration(e)) }

// Period — интервал.
func (e Every) Period() time.Duration { return time.Duration(e) }

// Valid — интервал положителен.
func (e Every) Valid() bool { return e > 0 }
