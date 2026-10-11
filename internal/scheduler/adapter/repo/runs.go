// Package repo — исходящие адаптеры модуля scheduler к PostgreSQL:
// таблица прогонов scheduler.scheduler_runs и служебные операции над
// таблицами других модулей по реестру служебных доступов
// (tenant-isolation.md, раздел 5). Запросы — SQL-строками: таблиц мало, а
// запросы к чужим схемам моделями модуля не порождаются
// (00-conventions.md, раздел 10.3).
package repo

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/pg"
	"alveola/internal/scheduler/app/lease"
	"alveola/internal/scheduler/app/report"
	"alveola/internal/scheduler/domain"
)

// Runs — таблица прогонов (1050101_scheduler_schema.sql). Строк
// организаций в ней нет — она платформенная, без RLS, и обращения идут в
// транзакции рабочей роли без контекста организации (InPlatformTx).
type Runs struct {
	pool *pg.Pool
}

var (
	_ lease.RunRepository = (*Runs)(nil)
	_ report.RunReader    = (*Runs)(nil)
)

// NewRuns — таблица прогонов над пулом приложения.
func NewRuns(pool *pg.Pool) *Runs { return &Runs{pool: pool} }

// maxCause — длина причины отказа в строке прогона: текст ошибки
// библиотеки может быть сколь угодно длинным, а для разбора нужна суть.
const maxCause = 2000

// Begin — lease.RunRepository: номер выдаёт база (GENERATED ALWAYS AS
// IDENTITY), он монотонен и служит ограждающим номером.
func (r *Runs) Begin(ctx context.Context, key, holder string, at time.Time) (int64, error) {
	var fence int64
	err := r.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			INSERT INTO scheduler.scheduler_runs (job_key, holder, started_at)
			VALUES ($1, $2, $3) RETURNING fence`, key, holder, at.UTC()).Scan(&fence)
	})
	if err != nil {
		return 0, fmt.Errorf("scheduler.scheduler_runs: начало прогона: %w", err)
	}
	return fence, nil
}

// Finish — lease.RunRepository.
func (r *Runs) Finish(ctx context.Context, fence int64, stats domain.Stats, at time.Time) error {
	return r.finish(ctx, fence, domain.OutcomeSucceeded, stats.Items, "", at)
}

// Fail — lease.RunRepository.
func (r *Runs) Fail(ctx context.Context, fence int64, cause string, at time.Time) error {
	if len(cause) > maxCause {
		cause = cause[:maxCause]
	}
	return r.finish(ctx, fence, domain.OutcomeFailed, 0, cause, at)
}

func (r *Runs) finish(ctx context.Context, fence int64, outcome domain.Outcome, items int64, cause string, at time.Time) error {
	err := r.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE scheduler.scheduler_runs
			SET finished_at = $2, outcome = $3, items = $4, error = NULLIF($5, '')
			WHERE fence = $1 AND finished_at IS NULL`, fence, at.UTC(), string(outcome), items, cause)
		return err
	})
	if err != nil {
		return fmt.Errorf("scheduler.scheduler_runs: исход прогона %d: %w", fence, err)
	}
	return nil
}

// Latest — lease.RunRepository: по индексу (job_key, fence).
func (r *Runs) Latest(ctx context.Context, key string) (int64, error) {
	var latest int64
	err := r.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT coalesce(max(fence), 0) FROM scheduler.scheduler_runs WHERE job_key = $1`, key).Scan(&latest)
	})
	if err != nil {
		return 0, fmt.Errorf("scheduler.scheduler_runs: последний прогон %s: %w", key, err)
	}
	return latest, nil
}

// Summaries — report.RunReader: последний успех и первый прогон по
// каждому заданию keys.
func (r *Runs) Summaries(ctx context.Context, keys []string) (map[string]report.Summary, error) {
	out := make(map[string]report.Summary, len(keys))
	err := r.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT job_key,
			       max(finished_at) FILTER (WHERE outcome = 'SUCCEEDED'),
			       min(started_at)
			FROM scheduler.scheduler_runs
			WHERE job_key = ANY ($1)
			GROUP BY job_key`, keys)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				key     string
				success sql.Null[time.Time]
				first   time.Time
			)
			if err := rows.Scan(&key, &success, &first); err != nil {
				return err
			}
			out[key] = report.Summary{LastSuccess: success.V, FirstStarted: first}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("scheduler.scheduler_runs: сводка прогонов: %w", err)
	}
	return out, nil
}
