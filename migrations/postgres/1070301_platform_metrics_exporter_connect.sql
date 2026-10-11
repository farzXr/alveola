-- +goose Up
-- R1.7.3 — подключение экспортёра метрик CloudNativePG к базе приложения.
--
-- Менеджер экземпляра CloudNativePG выполняет запросы метрик по
-- умолчанию (ConfigMap cnpg-default-monitoring: pg_replication,
-- pg_stat_archiver, pg_stat_database …) от имени роли
-- cnpg_metrics_exporter в базе приложения — у кластера alveola-pg это
-- база alveola. Инициализация кластера отзывает у PUBLIC все права на
-- базу (REVOKE ALL ON DATABASE alveola FROM PUBLIC, deploy/staging/
-- postgres.yaml), и без этого права каждый запрос отказывает «permission
-- denied for database "alveola"»: рядов cnpg_pg_replication_in_recovery,
-- cnpg_pg_replication_lag (AL-PG-FAILOVER, AL-PG-REPLAG) и
-- cnpg_pg_stat_archiver_* (AL-WAL-ARCHIVE, R1.8.2) в Prometheus нет.
--
-- Выдаётся только CONNECT: роль входит в pg_monitor (статистика и
-- настройки сервера), прав на схемы и таблицы приложения у неё нет, и
-- строк организаций она не читает (проверка — R1.8.2, make
-- verify-isolation). Роль создаёт оператор; в dev и тестах её нет, и
-- миграция ничего не делает. Миграцию выполняет владелец базы
-- (alveola_owner), поэтому право выдаётся без суперпользователя и в уже
-- работающих кластерах staging и prod, и в восстановленных из копии.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'cnpg_metrics_exporter') THEN
        EXECUTE format('GRANT CONNECT ON DATABASE %I TO cnpg_metrics_exporter', current_database());
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'cnpg_metrics_exporter') THEN
        EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM cnpg_metrics_exporter', current_database());
    END IF;
END
$$;
-- +goose StatementEnd
