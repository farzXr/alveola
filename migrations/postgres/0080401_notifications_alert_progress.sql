-- +goose Up
-- R0.8.4 — порядок событий тревоги у потребителя Notifications:
-- notifications.alert_progress (C4 L4 10d/01-alert-consumer.puml,
-- SeqGuard; 06-data-contracts.md, раздел 3.5: «Потребитель отбрасывает
-- сообщение с seq меньше уже обработанного — защита от
-- переупорядочивания при переигрывании DLQ»).
--
-- Строка на тревогу: номер последнего обработанного события (seq,
-- монотонен внутри тревоги, его присваивает Monitoring & Rules) и
-- состояние, которое это событие сообщило. Событие с seq не больше
-- записанного — повтор либо переигранное старое: «сработала» после
-- «подтверждена» иначе дало бы оповещение по подтверждённой тревоге.
-- Проверка и обновление — в той же транзакции, что и эффект события
-- (постановка доставок, отмена незавершённых).
--
-- Таблицы в модели данных (06, раздел 4.1) нет: SeqGuard описан портом
-- C4 без хранилища, а номер обязан переживать перезапуск — расхождение
-- передаётся в R0.10.6.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE notifications.alert_progress (
    alert_id   uuid        PRIMARY KEY,
    tenant_id  uuid        NOT NULL,
    last_seq   bigint      NOT NULL,
    -- alveola.common.v1.AlertState без префикса: FIRING — по
    -- AlertTriggered, ACKNOWLEDGED и RESOLVED — по AlertStateChanged.
    state      text        NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT alert_progress_state_check CHECK (state IN ('FIRING', 'ACKNOWLEDGED', 'RESOLVED'))
);

REVOKE ALL ON notifications.alert_progress FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON notifications.alert_progress TO alveola_app;

ALTER TABLE notifications.alert_progress ENABLE ROW LEVEL SECURITY;
ALTER TABLE notifications.alert_progress FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON notifications.alert_progress
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP TABLE notifications.alert_progress;
