-- +goose Up
-- R0.3.4 — исходящая таблица конвейера приёма ingestion.outbox.
--
-- Модулю Telemetry Ingestion собственные таблицы PostgreSQL не нужны
-- (06-data-contracts.md, раздел 4.2: его хранилище — ClickHouse). Но на
-- R0–R1 шина событий — outbox и очередь river (16-roadmap-backlog.md,
-- раздел 2.1; 13a, раздел 13), и публикация telemetry.validated обязана
-- пройти через исходящую таблицу ПРОИЗВОДИТЕЛЯ: запись в outbox чужой
-- схемы запрещена (06, раздел 4.2). Поэтому у модуля — схема ingestion с
-- одной таблицей outbox. На R2 конвейер публикует в Kafka напрямую
-- (10b/08-validated-producer.puml), и схема удаляется отдельной
-- миграцией вместе с переходом шины.
--
-- В этой таблице нет «доменного изменения», с которым событие пишется в
-- одной транзакции: она даёт конвейеру ту же гарантию, что Kafka —
-- событие записано надёжно до подтверждения входного сообщения брокеру
-- MQTT (bus.RawConsumer), а публикатор outbox доставит его подписчикам и
-- после падения процесса.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE SCHEMA ingestion;
REVOKE ALL ON SCHEMA ingestion FROM PUBLIC;
GRANT USAGE ON SCHEMA ingestion TO alveola_app;

-- tenant_id обязателен: публикуются только проверенные показания, а
-- организация у них известна (ResolveDevice).
SELECT platform.create_outbox('ingestion');

-- +goose Down
DROP TABLE ingestion.outbox;
DROP SCHEMA ingestion;
