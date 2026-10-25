-- +goose Up
-- R2.7.1 — журнал действий внутри организации audit.activity_log
-- (FR-35a, US-705; admin.proto, ActivityLogEntry; 06-data-contracts.md,
-- раздел 4.2, ACTIVITY_LOG; C4 L4 10j/08-audit-repository.puml).
--
-- Второй журнал модуля admin. В отличие от журнала операторов
-- audit.audit_log (действия сотрудников платформы, неизменяемый, читает
-- консоль поддержки) этот журнал — данные организации: действия её
-- участников и автоматики, читает владелец организации, хранится по
-- сроку тарифа и удаляется вместе с данными организации. Действий
-- сотрудников платформы в нём нет (US-705) — ограничение
-- activity_log_actor_type_check.
--
-- Пишет журнал потребитель события activity.recorded модуля admin
-- (рабочая роль в контексте организации события); модули-источники
-- кладут событие в свою исходящую таблицу в транзакции изменения.
-- Ключ строки — event_id события: повтор доставки строку не дублирует.
--
-- Новая таблица организации: RLS ENABLE + FORCE и политика рабочей роли
-- (00-conventions.md, раздел 10.1); удаление по заявке — ролью
-- alveola_data_eraser (И-13); очистка по сроку хранения поперёк
-- организаций — новой ролью alveola_activity_cleaner (И-15).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE audit.activity_log (
    -- event_id события activity.recorded (UUIDv7).
    activity_id uuid        PRIMARY KEY,
    -- Ссылка на tenants.tenants — без внешнего ключа: схема другого
    -- владельца (06, раздел 4.1).
    tenant_id   uuid        NOT NULL,
    -- USER, SYSTEM (alveola.common.v1.ActorType без PLATFORM_OPERATOR).
    actor_type  text        NOT NULL,
    -- USER — идентификатор пользователя, SYSTEM — имя процесса
    -- автоматики (Actor.system_job).
    actor_id    text        NOT NULL,
    -- alveola.admin.v1.ActivityAction без префикса.
    action      text        NOT NULL,
    -- Тип объекта — значения перечня targetType контракта.
    target_type text        NOT NULL,
    target_id   text,
    -- Площадка объекта; NULL — объект вне площадок либо нераспределён.
    site_id     uuid,
    -- Код основания из закрытого перечня источника (например, причина
    -- отзыва сертификата); свободного текста нет.
    reason_code text,
    occurred_at timestamptz NOT NULL,
    -- Конец срока хранения: occurred_at + срок истории тарифа
    -- организации; пересчитывается при смене тарифа.
    expires_at  timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL,
    CONSTRAINT activity_log_actor_type_check CHECK (actor_type IN ('USER', 'SYSTEM')),
    CONSTRAINT activity_log_actor_id_check CHECK (actor_id <> ''),
    CONSTRAINT activity_log_action_check CHECK (action IN (
        'ROLE_GRANTED', 'ROLE_REVOKED', 'SITE_ROLE_GRANTED', 'SITE_ROLE_REVOKED', 'MEMBER_INVITED',
        'MEMBER_REMOVED', 'DEVICE_BOUND', 'DEVICE_UNBOUND', 'DEVICE_SITE_CHANGED', 'RULE_CREATED',
        'RULE_UPDATED', 'RULE_DELETED', 'ALERT_ACKNOWLEDGED', 'ALERT_RESOLVED', 'PLAN_CHANGED',
        'DATA_EXPORT_REQUESTED', 'DATA_DELETION_REQUESTED', 'RETENTION_CLEANUP',
        'DEVICE_CERTIFICATE_REVOKED')),
    CONSTRAINT activity_log_target_type_check CHECK (target_type IN (
        'site', 'device', 'rule', 'alert', 'member', 'invitation', 'data_request', 'subscription', 'channel')),
    CONSTRAINT activity_log_expires_check CHECK (expires_at >= occurred_at)
);

-- Страница журнала организации: новые первыми (курсор — пара
-- occurred_at, activity_id).
CREATE INDEX activity_log_tenant_occurred_idx ON audit.activity_log (tenant_id, occurred_at DESC, activity_id DESC);
-- Очистка по сроку хранения поперёк организаций.
CREATE INDEX activity_log_expires_idx ON audit.activity_log (expires_at);

REVOKE ALL ON audit.activity_log FROM PUBLIC;
-- Чтение страницы, запись потребителем события, пересчёт срока при
-- смене тарифа (только expires_at). DELETE рабочей роли не нужен:
-- удаляют служебные роли И-13 и И-15.
GRANT SELECT, INSERT, UPDATE (expires_at) ON audit.activity_log TO alveola_app;

ALTER TABLE audit.activity_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit.activity_log FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON audit.activity_log
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- И-13 tenant-isolation.md: удаление журнала организации сагой удаления
-- данных (R1.5.3) — та же пара политик, что у таблиц организации.
GRANT USAGE ON SCHEMA audit TO alveola_data_eraser;
GRANT SELECT (tenant_id), DELETE ON audit.activity_log TO alveola_data_eraser;
CREATE POLICY eraser_read ON audit.activity_log FOR SELECT TO alveola_data_eraser
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY eraser_delete ON audit.activity_log FOR DELETE TO alveola_data_eraser
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- И-15 tenant-isolation.md: очистка записей с истёкшим сроком хранения
-- заданием планировщика поперёк организаций. Роль общая для кластера
-- (0020401_platform_roles.sql): создаётся условно; без наследования, с
-- правом SET ROLE. Права минимальные: прочитать для отбора идентификатор
-- и срок, удалить; политика пропускает только истёкшие записи —
-- действующую запись роль не видит и не удаляет, содержимое записи
-- (субъект, объект) ей недоступно.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_activity_cleaner') THEN
        CREATE ROLE alveola_activity_cleaner NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
END
$$;
-- +goose StatementEnd
GRANT alveola_activity_cleaner TO alveola WITH INHERIT FALSE, SET TRUE;
GRANT USAGE ON SCHEMA audit TO alveola_activity_cleaner;
GRANT SELECT (activity_id, expires_at), DELETE ON audit.activity_log TO alveola_activity_cleaner;
-- DELETE ... WHERE проверяет строки и по USING политик чтения
-- (00-conventions.md, раздел 10.3): нужны обе политики.
CREATE POLICY cleaner_read ON audit.activity_log FOR SELECT TO alveola_activity_cleaner
    USING (expires_at <= now());
CREATE POLICY cleaner_delete ON audit.activity_log FOR DELETE TO alveola_activity_cleaner
    USING (expires_at <= now());

-- +goose Down
DROP TABLE audit.activity_log;
REVOKE USAGE ON SCHEMA audit FROM alveola_activity_cleaner;
REVOKE USAGE ON SCHEMA audit FROM alveola_data_eraser;
-- Роль не удаляется: она общая для кластера, и на неё ссылаются другие
-- базы (шаблон тестов, вторая база dev).
REVOKE alveola_activity_cleaner FROM alveola;
