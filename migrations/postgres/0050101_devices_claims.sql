-- +goose Up
-- R0.5.1 — коды привязки устройств devices.device_claims и загрузка
-- партии непривязанных устройств (06-data-contracts.md, раздел 4.1,
-- DEVICE_CLAIMS; FR-14, FR-14b; tenant-isolation.md, строка И-1; C4 L4
-- 10f/06-claim-code-verifier.puml, 10f/07-attempt-limiter.puml).
--
-- Код привязки хранится ТОЛЬКО в виде имитовставки HMAC-SHA256 с ключом
-- crypto.hmac_key (claim_code_hmac): шестизначный код имеет 10⁶ значений,
-- и даже десятисимвольный обращается перебором по копии базы, если
-- хранить его простым хешем; без ключа имитовставка к коду не
-- возвращается. NULL — действующего кода нет: он погашен успешной
-- привязкой (одноразовость, FR-14b) и будет перевыпущен отвязкой.
-- failed_attempts и locked_until — счётчик неуспешных попыток привязки по
-- устройству и блокировка по времени (FR-14a, R0.5.3): locked_until, а не
-- булев признак, — блокировка снимается сама.
--
-- tenant_id в таблице нет: код принадлежит устройству, а не организации,
-- и до привязки организации у устройства нет. Поэтому RLS здесь не
-- применяется (06, раздел 4.3: политика — у таблиц с tenant_id), а доступ
-- ограничен правами: рабочей роли таблица недоступна вовсе, читать и
-- писать её может только роль привязки alveola_binder.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE devices.device_claims (
    -- Внутрисхемный внешний ключ: код без устройства не существует.
    device_id       uuid        PRIMARY KEY REFERENCES devices.devices (device_id) ON DELETE CASCADE,
    claim_code_hmac bytea,
    -- Тип integer, а не bigint: счётчик сбрасывается при каждой
    -- блокировке и не превышает предела попыток (FR-14a: 5).
    -- squawk-ignore prefer-bigint-over-int
    failed_attempts integer     NOT NULL DEFAULT 0,
    locked_until    timestamptz,
    -- Момент выпуска действующего кода: загрузка партии, отвязка,
    -- перевыпуск поддержкой.
    rotated_at      timestamptz NOT NULL,
    CONSTRAINT device_claims_hmac_check CHECK (claim_code_hmac IS NULL OR octet_length(claim_code_hmac) = 32),
    CONSTRAINT device_claims_failed_attempts_check CHECK (failed_attempts >= 0)
);

REVOKE ALL ON devices.device_claims FROM PUBLIC;

-- И-1 (tenant-isolation.md, раздел 5), загрузка партии: устройство
-- партии заносится в реестр НЕПРИВЯЗАННЫМ (tenant_id IS NULL), а под
-- общей политикой tenant_isolation такую строку не вставить —
-- WITH CHECK (tenant_id = <контекст>) для NULL ложно при любом контексте.
-- Роль привязки — единственная роль реестра, работающая с
-- непривязанными устройствами, — получает вставку ровно таких строк и
-- только перечисленных колонок: организацию, площадку, помещение,
-- статус организации и срок хранения ей не задать.
GRANT USAGE ON SCHEMA devices TO alveola_binder;
GRANT INSERT (device_id, serial_number, status, provisioned_at) ON devices.devices TO alveola_binder;
CREATE POLICY binder_provision ON devices.devices
    FOR INSERT TO alveola_binder
    WITH CHECK (tenant_id IS NULL AND status = 'PROVISIONED');
GRANT INSERT ON devices.device_claims TO alveola_binder;

-- +goose Down
DROP POLICY binder_provision ON devices.devices;
REVOKE ALL ON devices.devices FROM alveola_binder;
REVOKE USAGE ON SCHEMA devices FROM alveola_binder;
DROP TABLE devices.device_claims;
