-- +goose Up
-- R1.7.2 — инциденты и окна планового обслуживания платформы для сводки
-- состояния (FR-36, US-803; admin.proto: RecordPlatformAlert,
-- GetPlatformStatus; C4 L4 10j/09 Platform Health Collector).
--
-- Схема audit — схема модуля Platform Admin & Audit (06-data-contracts.md,
-- раздел 4.2). Колонки tenant_id нет: сводка одинакова для всех
-- организаций (BR-21) и данных организаций не содержит (10j/09,
-- noTenantDataRule). Поэтому таблицы не под RLS и доступны рабочей роли
-- без контекста организации — транзакцией pg.Pool.InPlatformTx, как
-- scheduler.scheduler_runs. Журнал аудита audit.audit_log эти права не
-- затрагивают: у рабочей роли на нём по-прежнему только SELECT под
-- политикой организации.
--
-- Сводка строится по этим таблицам, а не запросом к Prometheus: отказ
-- средств наблюдаемости не должен делать недоступной и сводку о нём
-- (описание getPlatformStatus в alveola-api.yaml).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE audit.platform_incidents (
    incident_id uuid        PRIMARY KEY,
    -- ALERT — из оповещения Alertmanager (вебхук служебного слушателя);
    -- MANUAL — объявлен дежурным (alveola status incident open).
    source      text        NOT NULL,
    -- Ключ оповещения: SHA-256 имени и меток (у одного оповещения
    -- Alertmanager метки постоянны); у объявленного вручную — NULL.
    alert_key   text,
    alert_name  text,
    -- alveola-api.yaml, PlatformStatus.incidents.severity — в верхнем
    -- регистре, как прочие перечисления в базе (00-conventions.md, раздел 6).
    severity    text        NOT NULL,
    -- OUTAGE — платформа недоступна (засчитывается в простой и даёт
    -- состояние majorOutage); DEGRADED — работает с деградацией.
    impact      text        NOT NULL,
    -- Текст для клиентов: без технических подробностей и персональных
    -- данных (аннотация public_summary правила либо текст дежурного).
    summary     text        NOT NULL,
    started_at  timestamptz NOT NULL,
    resolved_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT platform_incidents_source_check CHECK (source IN ('ALERT', 'MANUAL')),
    CONSTRAINT platform_incidents_alert_check CHECK ((source = 'ALERT') = (alert_key IS NOT NULL)),
    CONSTRAINT platform_incidents_severity_check CHECK (severity IN ('SEV1', 'SEV2', 'SEV3')),
    CONSTRAINT platform_incidents_impact_check CHECK (impact IN ('OUTAGE', 'DEGRADED')),
    CONSTRAINT platform_incidents_summary_check CHECK (length(summary) BETWEEN 1 AND 500),
    CONSTRAINT platform_incidents_period_check CHECK (resolved_at IS NULL OR resolved_at >= started_at)
);

-- Открытый инцидент одного оповещения — один: повторные уведомления
-- Alertmanager (repeat_interval) и две реплики приложения не создают второй.
CREATE UNIQUE INDEX platform_incidents_open_alert_idx
    ON audit.platform_incidents (alert_key) WHERE resolved_at IS NULL;
-- Окно 30 суток доступности и перечень за 7 суток.
CREATE INDEX platform_incidents_started_idx ON audit.platform_incidents (started_at);

CREATE TABLE audit.maintenance_windows (
    window_id                   uuid        PRIMARY KEY,
    starts_at                   timestamptz NOT NULL,
    ends_at                     timestamptz NOT NULL,
    description                 text        NOT NULL,
    -- admin.proto, MaintenanceWindow.critical_delivery_preserved: без
    -- этой гарантии обслуживание засчитывается как простой (04-sla.md,
    -- раздел 3.1).
    critical_delivery_preserved boolean     NOT NULL,
    -- Момент объявления: уведомление не позднее чем за 72 часа — условие,
    -- при котором окно не засчитывается как простой.
    announced_at                timestamptz NOT NULL,
    cancelled_at                timestamptz,
    CONSTRAINT maintenance_windows_period_check CHECK (ends_at > starts_at),
    CONSTRAINT maintenance_windows_description_check CHECK (length(description) BETWEEN 1 AND 500)
);

CREATE INDEX maintenance_windows_ends_idx ON audit.maintenance_windows (ends_at);

REVOKE ALL ON audit.platform_incidents, audit.maintenance_windows FROM PUBLIC;
-- Удалять рабочей роли незачем: история инцидентов — основа фактической
-- доступности за 30 суток и разбора после инцидента.
GRANT SELECT, INSERT, UPDATE ON audit.platform_incidents, audit.maintenance_windows TO alveola_app;

-- +goose Down
DROP TABLE audit.maintenance_windows;
DROP TABLE audit.platform_incidents;
