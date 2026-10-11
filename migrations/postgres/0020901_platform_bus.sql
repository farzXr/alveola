-- +goose Up
-- R0.2.9 — журнал доставок внутрипроцессной шины (platform/msgbus/inproc;
-- решение ОВ-2, 01-decisions.md; 13a-technology-stack.md, раздел 13:
-- «Kafka → таблица OUTBOX и очередь river в PostgreSQL»).
--
-- Публикатор outbox (R0.2.8) передаёт событие шине, шина ставит по
-- заданию river на каждого подписчика топика и записывает доставку сюда —
-- в одной транзакции. Таблица даёт три свойства, которых нет у самой
-- очереди river:
--   1. идемпотентность по event_id: первичный ключ (consumer, event_id)
--      отсекает повторную передачу того же события публикатором
--      (at-least-once после его падения), а статус — повторное выполнение
--      уже обработанного задания;
--   2. порядок в пределах ключа партиционирования («tenant_id:device_id»,
--      NFR-SCAL-1): задание не обрабатывается, пока у того же подписчика
--      есть незавершённая доставка того же ключа с меньшим delivery_seq;
--   3. учёт исхода: PROCESSED либо FAILED (попытки исчерпаны или дефект
--      данных — тогда сообщение в platform.failed_messages, R0.2.10).
--
-- Колонки tenant_id нет: организация входит в partition_key текстом, а
-- тело события хранится в задании river. Поэтому таблица не подлежит RLS
-- (в ней нет данных организации) и доступна рабочей роли без контекста —
-- транзакцией pg.Pool.InPlatformTx.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE platform.bus_deliveries (
    consumer      text        NOT NULL,
    event_id      uuid        NOT NULL,
    topic         text        NOT NULL,
    partition_key text        NOT NULL,
    -- Порядок постановки: публикатор отдаёт записи одного ключа строго по
    -- seq outbox, поэтому порядок delivery_seq внутри (consumer,
    -- partition_key) совпадает с порядком событий.
    delivery_seq  bigint      GENERATED ALWAYS AS IDENTITY,
    status        text        NOT NULL DEFAULT 'PENDING',
    -- Задание river доставки. Задание следующего события ключа ставится
    -- в состоянии pending и открывается по этому номеру, когда доставка
    -- предыдущего завершена. NULL — только внутри транзакции постановки.
    job_id        bigint,
    created_at    timestamptz NOT NULL DEFAULT now(),
    finished_at   timestamptz,
    PRIMARY KEY (consumer, event_id),
    CONSTRAINT bus_deliveries_status_check
        CHECK (status IN ('PENDING', 'PROCESSED', 'FAILED')),
    CONSTRAINT bus_deliveries_finished_check
        CHECK ((status = 'PENDING') = (finished_at IS NULL))
);

-- Поиск незавершённой предшественницы того же ключа у того же
-- подписчика. Частичный: завершённые доставки в него не попадают.
CREATE INDEX bus_deliveries_pending_idx
    ON platform.bus_deliveries (consumer, partition_key, delivery_seq)
    WHERE status = 'PENDING';
-- Очистка завершённых доставок по сроку хранения.
CREATE INDEX bus_deliveries_finished_idx
    ON platform.bus_deliveries (finished_at)
    WHERE status <> 'PENDING';

REVOKE ALL ON platform.bus_deliveries FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON platform.bus_deliveries TO alveola_app;

-- +goose Down
DROP TABLE platform.bus_deliveries;
