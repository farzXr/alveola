// Package lease — ограждение прогонов заданий планировщика номером
// прогона (C4 L4 10k/02-single-run-guard.puml; решение Р-2).
//
// Однократность обеспечивают три механизма, у каждого своя роль
// (10k/README.md):
//
//   - выбор активной реплики — лидерство river по таблице river_leader
//     схемы scheduler (platform/jobs): периодическое задание ставит только
//     лидер;
//   - взаимное исключение прогонов одного типа — ограничение уникальности
//     задания river (UniqueOpts: у периодических — в пределах периода, у
//     заданий заявок — по аргументам);
//   - ограждение записи во внешние хранилища — номер прогона из
//     scheduler.scheduler_runs. Здесь — только он.
//
// Собственной таблицы аренды и советующих блокировок на время задания
// нет: блокировка держала бы транзакцию открытой минуты (10k/02,
// whyNotXactLock), а четвёртый механизм для того же свойства — четвёртое
// место, где оно расходится.
package lease

import (
	"context"
	"errors"
	"fmt"
	"time"

	"alveola/internal/platform/clock"
	"alveola/internal/scheduler/domain"
)

// Job — задание прогона: Name — имя для отчёта и метрик (ограниченный
// перечень: outbox-cleanup, data-export), Key — область ограждения. У
// периодического задания область — само задание (Key пуст — равен Name),
// у задания заявки — заявка: data-export/<request_id>.
type Job struct {
	Name string
	Key  string
}

// key — область ограждения.
func (j Job) key() string {
	if j.Key != "" {
		return j.Key
	}
	return j.Name
}

// RunRepository — таблица прогонов scheduler.scheduler_runs (10k/02,
// runsTable): номер прогона монотонен, присваивается базой и служит
// ограждающим номером — двух счётчиков для одного понятия нет. Тот же
// порт читает отчёт о прогонах (app/report).
type RunRepository interface {
	// Begin записывает начало прогона и возвращает его номер.
	Begin(ctx context.Context, key, holder string, at time.Time) (fence int64, err error)
	// Finish отмечает успешное завершение прогона fence.
	Finish(ctx context.Context, fence int64, stats domain.Stats, at time.Time) error
	// Fail отмечает отказ прогона fence с причиной.
	Fail(ctx context.Context, fence int64, cause string, at time.Time) error
	// Latest — наибольший номер прогона области key; 0 — прогонов не было.
	Latest(ctx context.Context, key string) (int64, error)
}

// Observer — отчёт о прогонах (app/report.Reporter): счётчик исходов и
// длительность. nil — без отчёта.
type Observer interface {
	Observe(ctx context.Context, job string, outcome domain.Outcome, d time.Duration)
}

// Guard выдаёт прогону ограждающий номер и записывает его исход.
type Guard struct {
	runs     RunRepository
	holder   string
	clock    clock.Clock
	observer Observer
}

// New — ограждение над таблицей прогонов; holder — экземпляр процесса
// (app.instance_id, в кластере — имя пода): кто держал прогон.
func New(runs RunRepository, holder string, clk clock.Clock, observer Observer) *Guard {
	return &Guard{runs: runs, holder: holder, clock: clk, observer: observer}
}

// Fence — ограждающий номер прогона. Каждая запись во внешнее хранилище
// (аналитическое, объектное, движок авторизации), где транзакции базы не
// действуют, предваряется Check (10k/02, fencingRule).
type Fence struct {
	key    string
	number int64
	runs   RunRepository
}

// Number — номер прогона.
func (f Fence) Number() int64 { return f.number }

// Check — прогон всё ещё последний в своей области; иначе
// domain.ErrFenced: то же задание начато заново, и этот экземпляр
// обязан остановиться.
func (f Fence) Check(ctx context.Context) error {
	latest, err := f.runs.Latest(ctx, f.key)
	if err != nil {
		return fmt.Errorf("scheduler: проверка ограждающего номера: %w", err)
	}
	if latest > f.number {
		return fmt.Errorf("%w: прогон %d, последний %d (%s)", domain.ErrFenced, f.number, latest, f.key)
	}
	return nil
}

// WithFence выполняет fn как прогон задания job: записывает начало,
// передаёт fn ограждающий номер и записывает исход. Отказ fn — Fail и та
// же ошибка (river повторит задание с отсрочкой, а повтор получит новый
// номер); domain.ErrFenced из fn — тоже исход FAILED, но исполнитель
// задания его не повторяет (Fenced).
//
// Взаимного исключения WithFence не реализует: его даёт уникальность
// задания river (10k/02, Guard). Отказ записи исхода не меняет исход fn:
// эффект уже произошёл, а строка без исхода — та же, что после отказа
// процесса.
func (g *Guard) WithFence(ctx context.Context, job Job, fn func(ctx context.Context, f Fence) (domain.Stats, error)) error {
	started := g.clock.Now()
	number, err := g.runs.Begin(ctx, job.key(), g.holder, started)
	if err != nil {
		return fmt.Errorf("scheduler: начало прогона %s: %w", job.key(), err)
	}
	stats, runErr := fn(ctx, Fence{key: job.key(), number: number, runs: g.runs})
	finished := g.clock.Now()
	outcome := domain.OutcomeSucceeded
	if runErr != nil {
		outcome = domain.OutcomeFailed
		// Исход пишется и после отмены контекста задания (остановка
		// процесса при выкате): иначе прерванный прогон выглядел бы
		// выполняющимся.
		if err := g.runs.Fail(context.WithoutCancel(ctx), number, runErr.Error(), finished); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("scheduler: отметка отказа прогона %d: %w", number, err))
		}
	} else if err := g.runs.Finish(context.WithoutCancel(ctx), number, stats, finished); err != nil {
		outcome = domain.OutcomeFailed
		runErr = fmt.Errorf("scheduler: отметка завершения прогона %d: %w", number, err)
	}
	if g.observer != nil {
		g.observer.Observe(ctx, job.Name, outcome, finished.Sub(started))
	}
	return runErr
}

// Fenced — ошибка означает вытеснение прогона более новым: исполнитель
// задания возвращает river успех (повтор вытесненного прогона снова
// конкурировал бы с новым), а не ошибку.
func Fenced(err error) bool { return errors.Is(err, domain.ErrFenced) }
