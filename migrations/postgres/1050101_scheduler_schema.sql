-- +goose Up
-- R1.5.1 — схема модуля Scheduler (06-data-contracts.md, раздел 4.2:
-- «scheduler — таблицы river, SCHEDULER_RUNS») и таблица прогонов
-- scheduler.scheduler_runs (13a-technology-stack.md, раздел 5;
-- C4 L4 10k/02-single-run-guard.puml, runsTable; 10k/09).
--
-- Таблица прогонов служит трём целям сразу, и это намеренно (10k/02):
-- номер прогона — он же ограждающий номер записи во внешние хранилища,
-- он же запись отчёта о выполнении, он же признак «когда был последний
-- успех» для оповещения об отсутствии прогона (AL-SCHED-MISS).
--
-- Колонки tenant_id нет: прогон — работа планировщика, а не данные
-- организации; задание заявки организации ссылается на заявку ключом
-- ограждения (data-export/<request_id>). Поэтому таблица не подлежит RLS
-- и доступна рабочей роли без контекста — транзакцией
-- pg.Pool.InPlatformTx, как platform.bus_deliveries.
--
-- Таблицы очереди river схемы создаёт Go-миграция 1050102_scheduler_river.go.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE SCHEMA scheduler;
REVOKE ALL ON SCHEMA scheduler FROM PUBLIC;
GRANT USAGE ON SCHEMA scheduler TO alveola_app;

CREATE TABLE scheduler.scheduler_runs (
    -- Номер прогона: монотонен, присваивается базой при вставке и служит
    -- ограждающим номером — отдельного счётчика нет (10k/02).
    fence       bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- Область ограждения: имя периодического задания либо задание заявки.
    job_key     text        NOT NULL,
    -- Экземпляр процесса, выполнявший прогон (app.instance_id — имя пода).
    holder      text        NOT NULL,
    started_at  timestamptz NOT NULL,
    finished_at timestamptz,
    -- alveola.admin.v1.ActionOutcome без префикса.
    outcome     text,
    -- Единиц работы за прогон (удалённых записей, обработанных заявок).
    items       bigint      NOT NULL DEFAULT 0,
    -- Причина отказа (текст ошибки, без персональных данных: задания
    -- оперируют идентификаторами).
    error       text,
    CONSTRAINT scheduler_runs_outcome_check CHECK (outcome IN ('SUCCEEDED', 'FAILED')),
    CONSTRAINT scheduler_runs_finished_check CHECK ((finished_at IS NULL) = (outcome IS NULL)),
    CONSTRAINT scheduler_runs_job_key_check CHECK (job_key <> '')
);

-- Проверка ограждения «последний номер области» и сводка по заданию.
CREATE INDEX scheduler_runs_job_idx ON scheduler.scheduler_runs (job_key, fence);

REVOKE ALL ON scheduler.scheduler_runs FROM PUBLIC;
-- Удалять прогоны рабочей роли незачем: история нужна для разбора «почему
-- данные клиента не удалились в срок» (10k/09, Run).
GRANT SELECT, INSERT, UPDATE ON scheduler.scheduler_runs TO alveola_app;

-- +goose Down
DROP TABLE scheduler.scheduler_runs;
DROP SCHEMA scheduler;
