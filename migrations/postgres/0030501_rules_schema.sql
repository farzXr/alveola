-- +goose Up
-- R0.3.5 — схема rules: пороговые правила, тревоги и состояние оценки
-- (06-data-contracts.md, разделы 4.1, 4.1.1, 4.1.2, 4.2; monitoring_rules.proto;
-- C4 L4 10c/08-rule-state-store.puml, 10c/12-alert-repository.puml).
--
-- Таблицы создаются сразу с полным набором колонок и ограничений модели
-- данных: задачи этапа R0.7 (CRUD правил, жизненный цикл тревог,
-- напоминания, подтверждение, гистерезис) добавляют поведение, а не
-- колонки. Очередь river схемы rules (напоминания, решение Р-3) создаёт
-- Go-миграция 0030502_rules_river.go.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE SCHEMA rules;
REVOKE ALL ON SCHEMA rules FROM PUBLIC;
GRANT USAGE ON SCHEMA rules TO alveola_app;

-- Пороговое правило (ThresholdRule). Значения перечислений —
-- alveola.common.v1.Metric, ComparisonOperator, Severity и
-- alveola.monitoringrules.v1.RuleScope без префикса.
CREATE TABLE rules.rules (
    rule_id             uuid             PRIMARY KEY,
    tenant_id           uuid             NOT NULL,
    -- Ссылки на devices.devices и tenants.sites — без внешнего ключа:
    -- схемы разных владельцев (06, раздел 4.1.1).
    device_id           uuid,
    site_id             uuid,
    scope               text             NOT NULL,
    metric              text             NOT NULL,
    operator            text             NOT NULL,
    value               double precision NOT NULL,
    -- Порог возврата; NULL — не задан, действует умолчание по оператору
    -- (GT, GTE: value − 0,05 × |value|; LT, LTE: value + 0,05 × |value|).
    -- Ноль — законное значение, поэтому признак «не задан» — NULL.
    hysteresis_value    double precision,
    -- Выдержка и период напоминания: «не задано» в контракте означает
    -- 60 и 900 секунд; хранится уже разрешённое значение. Тип integer:
    -- поле контракта int32, значения ограничены CHECK.
    -- squawk-ignore prefer-bigint-over-int
    for_duration_sec    integer          NOT NULL DEFAULT 60,
    -- squawk-ignore prefer-bigint-over-int
    repeat_interval_sec integer          NOT NULL DEFAULT 900,
    severity            text             NOT NULL,
    enabled             boolean          NOT NULL DEFAULT true,
    created_at          timestamptz      NOT NULL DEFAULT now(),
    updated_at          timestamptz      NOT NULL DEFAULT now(),
    -- Мягкое удаление: жёсткое либо роняло бы ссылку alerts.rule_id, либо
    -- стирало бы журнал тревог (FR-31).
    deleted_at          timestamptz,
    CONSTRAINT rules_scope_check CHECK (
        (scope = 'DEVICE' AND device_id IS NOT NULL AND site_id IS NULL)
        OR (scope = 'SITE' AND site_id IS NOT NULL AND device_id IS NULL)),
    CONSTRAINT rules_metric_check CHECK (metric IN ('CO2_PPM', 'TEMPERATURE_C', 'HUMIDITY_PCT', 'AQI')),
    CONSTRAINT rules_operator_check CHECK (operator IN ('GT', 'GTE', 'LT', 'LTE')),
    CONSTRAINT rules_severity_check CHECK (severity IN ('INFO', 'WARNING', 'CRITICAL')),
    -- Инвариант гистерезиса для ВСЕХ операторов (10c/07, hysteresisDefault).
    CONSTRAINT rules_hysteresis_check CHECK (hysteresis_value IS NULL
        OR (operator IN ('GT', 'GTE') AND hysteresis_value <= value)
        OR (operator IN ('LT', 'LTE') AND hysteresis_value >= value)),
    CONSTRAINT rules_for_duration_check CHECK (for_duration_sec >= 0),
    CONSTRAINT rules_repeat_interval_check CHECK (repeat_interval_sec >= 0)
);

-- Загрузка эффективного набора правил (06, раздел 4.1.1, индексы).
CREATE INDEX rules_tenant_device_idx ON rules.rules (tenant_id, device_id) WHERE deleted_at IS NULL;
CREATE INDEX rules_tenant_site_idx ON rules.rules (tenant_id, site_id) WHERE deleted_at IS NULL;

-- Тревога. alert_id присваивает Monitoring & Rules и не переприсваивает
-- (FR-22c). metric, threshold, site_id — снимки на момент срабатывания.
CREATE TABLE rules.alerts (
    alert_id                uuid             PRIMARY KEY,
    tenant_id               uuid             NOT NULL,
    device_id               uuid             NOT NULL,
    site_id                 uuid,
    -- NULL — системная тревога (потеря связи, FR-23).
    rule_id                 uuid,
    kind                    text             NOT NULL,
    state                   text             NOT NULL,
    resolution              text,
    -- tenant_id:device_id:rule_id:kind (monitoring_rules.proto, Alert).
    dedup_key               text             NOT NULL,
    severity                text             NOT NULL,
    metric                  text,
    value                   double precision,
    threshold               double precision,
    -- Номер последнего события тревоги в alerts.events: по нему
    -- потребитель отбрасывает переупорядоченные сообщения.
    seq                     bigint           NOT NULL,
    -- squawk-ignore prefer-bigint-over-int
    repeat_index            integer          NOT NULL DEFAULT 0,
    triggered_at            timestamptz      NOT NULL,
    acknowledged_at         timestamptz,
    acknowledged_by_user_id uuid,
    resolved_at             timestamptz,
    CONSTRAINT alerts_kind_check CHECK (kind IN ('THRESHOLD_BREACH', 'DEVICE_OFFLINE')),
    CONSTRAINT alerts_state_check CHECK (state IN ('FIRING', 'ACKNOWLEDGED', 'RESOLVED')),
    CONSTRAINT alerts_resolution_check CHECK (resolution IN (
        'RECOVERY_CONFIRMED', 'MANUAL', 'DEVICE_ONLINE', 'DEVICE_UNBOUND', 'RULE_DELETED')),
    CONSTRAINT alerts_severity_check CHECK (severity IN ('INFO', 'WARNING', 'CRITICAL')),
    CONSTRAINT alerts_metric_check CHECK (metric IN ('CO2_PPM', 'TEMPERATURE_C', 'HUMIDITY_PCT', 'AQI')),
    -- Пороговая тревога — по правилу и со снимком метрики, значения и
    -- порога; тревога о потере связи — без правила.
    CONSTRAINT alerts_threshold_fields_check CHECK (kind <> 'THRESHOLD_BREACH'
        OR (rule_id IS NOT NULL AND metric IS NOT NULL AND value IS NOT NULL AND threshold IS NOT NULL)),
    CONSTRAINT alerts_offline_rule_check CHECK (kind <> 'DEVICE_OFFLINE' OR rule_id IS NULL),
    -- Закрытая тревога — с моментом и основанием закрытия, открытая — без.
    CONSTRAINT alerts_resolved_check CHECK ((state = 'RESOLVED') = (resolved_at IS NOT NULL)
        AND (state = 'RESOLVED') = (resolution IS NOT NULL)),
    CONSTRAINT alerts_acknowledged_check CHECK ((acknowledged_at IS NULL) = (acknowledged_by_user_id IS NULL)),
    CONSTRAINT alerts_seq_check CHECK (seq > 0),
    CONSTRAINT alerts_repeat_index_check CHECK (repeat_index >= 0)
);

-- Одна открытая тревога на ключ подавления (FR-22a). Индекс ЧАСТИЧНЫЙ:
-- полный запрещал бы новую тревогу после закрытия прежней (06, раздел
-- 4.1.1).
CREATE UNIQUE INDEX alerts_open_dedup_key ON rules.alerts (tenant_id, dedup_key)
    WHERE state IN ('FIRING', 'ACKNOWLEDGED');
-- Списки тревог (06, раздел 4.1.1, индексы).
CREATE INDEX alerts_tenant_state_idx ON rules.alerts (tenant_id, state, triggered_at DESC);
CREATE INDEX alerts_tenant_site_open_idx ON rules.alerts (tenant_id, site_id, triggered_at DESC)
    WHERE state IN ('FIRING', 'ACKNOWLEDGED');
CREATE INDEX alerts_tenant_device_idx ON rules.alerts (tenant_id, device_id, triggered_at DESC);

-- Монотонный номер событий тревог (06, раздел 4.1.1: ALERTS.seq).
-- Последовательность одна на схему: монотонная поперёк организаций, она
-- монотонна и внутри каждой тревоги — это всё, что требуется
-- потребителю.
CREATE SEQUENCE rules.alert_event_seq;

-- Состояние оценки правила на паре «правило × устройство»
-- (06, раздел 4.1.2; 10c/08: колонка phase из четырёх фаз автомата
-- 10c/07 вместо side). Отсутствие строки — фаза NORMAL.
CREATE TABLE rules.rule_eval_state (
    tenant_id  uuid        NOT NULL,
    rule_id    uuid        NOT NULL,
    device_id  uuid        NOT NULL,
    phase      text        NOT NULL,
    since_at   timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, rule_id, device_id),
    CONSTRAINT rule_eval_state_phase_check CHECK (phase IN ('NORMAL', 'PENDING', 'FIRING', 'RECOVERING'))
);

REVOKE ALL ON rules.rules, rules.alerts, rules.rule_eval_state FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON rules.rules TO alveola_app;
GRANT SELECT, INSERT, UPDATE ON rules.alerts TO alveola_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON rules.rule_eval_state TO alveola_app;
GRANT USAGE ON SEQUENCE rules.alert_event_seq TO alveola_app;

ALTER TABLE rules.rules ENABLE ROW LEVEL SECURITY;
ALTER TABLE rules.rules FORCE ROW LEVEL SECURITY;
ALTER TABLE rules.alerts ENABLE ROW LEVEL SECURITY;
ALTER TABLE rules.alerts FORCE ROW LEVEL SECURITY;
ALTER TABLE rules.rule_eval_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE rules.rule_eval_state FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON rules.rules
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY tenant_isolation ON rules.alerts
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY tenant_isolation ON rules.rule_eval_state
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- Исходящая таблица модуля (R0.2.8): события тревог alerts.events.
SELECT platform.create_outbox('rules');

-- +goose Down
DROP TABLE rules.outbox;
DROP TABLE rules.rule_eval_state;
DROP SEQUENCE rules.alert_event_seq;
DROP TABLE rules.alerts;
DROP TABLE rules.rules;
DROP SCHEMA rules;
