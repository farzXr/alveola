-- +goose Up
-- R1.1.3 — реестр операционных сертификатов устройств
-- devices.device_certificates (06-data-contracts.md, раздел 4.1,
-- DEVICE_CERTIFICATES; device_identity.proto, CertificateState и
-- RevocationReason; C4 L4 10f/02-certificate-issuer.puml) и роль выпуска
-- alveola_provisioner (tenant-isolation.md, строка И-10).
--
-- Колонки 06 и две добавленные:
--   fingerprint_sha256 — отпечаток ЗАВОДСКОГО сертификата, по которому
--     выпущен операционный: по нему проверяется перечень запрещённых
--     заводских сертификатов при повторном выпуске (06, раздел 4.1.1,
--     индекс; T-18c) — запрещён тот, по которому выпущен сертификат,
--     отозванный как COMPROMISED;
--   public_key_sha256 — SHA-256 открытого ключа запроса: повтор выпуска с
--     тем же ключом возвращает тот же сертификат (идемпотентность), а
--     ротация (R1.1.6) отличает новый ключ от прежнего;
--   certificate_pem — выпущенный сертификат с цепочкой: без него повтор
--     после потери ответа вернуть нечего. Сертификат — открытые данные,
--     закрытого ключа в таблице нет и быть не может (10f/02).
--
-- tenant_id в таблице нет: сертификат удостоверяет устройство, а не
-- организацию (FR-13), и выпускается до привязки. RLS не применяется (06,
-- раздел 4.3), доступ ограничен правами: рабочей роли таблица недоступна,
-- читать и писать её может только роль выпуска.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- Роль строки И-10. Роли общие для кластера (0020401_platform_roles.sql):
-- создаётся условно; без наследования, с правом SET ROLE.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_provisioner') THEN
        CREATE ROLE alveola_provisioner NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
END
$$;
-- +goose StatementEnd
GRANT alveola_provisioner TO alveola WITH INHERIT FALSE, SET TRUE;

CREATE TABLE devices.device_certificates (
    certificate_id     uuid        PRIMARY KEY,
    -- Внутрисхемный внешний ключ: сертификат без устройства не существует.
    device_id          uuid        NOT NULL REFERENCES devices.devices (device_id),
    -- Серийный номер в шестнадцатеричном виде, нижний регистр.
    serial_hex         text        NOT NULL,
    fingerprint_sha256 text        NOT NULL,
    public_key_sha256  text        NOT NULL,
    certificate_pem    text        NOT NULL,
    -- alveola.deviceidentity.v1.CertificateState без префикса.
    status             text        NOT NULL,
    -- alveola.deviceidentity.v1.RevocationReason без префикса.
    revocation_reason  text,
    issued_at          timestamptz NOT NULL,
    expires_at         timestamptz NOT NULL,
    revoked_at         timestamptz,
    CONSTRAINT device_certificates_serial_hex_key UNIQUE (serial_hex),
    CONSTRAINT device_certificates_status_check CHECK (status IN (
        'ISSUED', 'ACTIVE', 'PENDING_SUPERSEDE', 'REVOKED', 'EXPIRED')),
    CONSTRAINT device_certificates_reason_check CHECK (revocation_reason IN (
        'UNBOUND', 'REBOUND', 'COMPROMISED', 'SUPERSEDED', 'TENANT_DELETED', 'LOST', 'DECOMMISSIONED')),
    -- Отозванный и только он имеет причину и момент отзыва.
    CONSTRAINT device_certificates_revoked_check CHECK (
        (status = 'REVOKED') = (revoked_at IS NOT NULL AND revocation_reason IS NOT NULL)),
    -- Срок — не больше 90 суток (FR-17c) с допуском минуты: центр сдвигает
    -- начало срока на минуту назад (backdate).
    CONSTRAINT device_certificates_validity_check CHECK (
        expires_at > issued_at AND expires_at <= issued_at + interval '90 days 1 minute'),
    CONSTRAINT device_certificates_hex_check CHECK (
        serial_hex ~ '^[0-9a-f]+$' AND fingerprint_sha256 ~ '^[0-9a-f]{64}$' AND public_key_sha256 ~ '^[0-9a-f]{64}$')
);

-- 06-data-contracts.md, раздел 4.1.1: перечень запрещённых заводских
-- сертификатов при повторном выпуске. И сертификаты устройства, новые
-- первыми, — правила повторного выпуска (10f/01).
CREATE INDEX device_certificates_fingerprint_idx ON devices.device_certificates (fingerprint_sha256);
CREATE INDEX device_certificates_device_idx ON devices.device_certificates (device_id, issued_at DESC);

REVOKE ALL ON devices.device_certificates FROM PUBLIC;

-- И-10 (tenant-isolation.md, раздел 5): выпуск без контекста организации —
-- устройство может быть ещё не привязано, а у привязанного организация
-- выпуску не нужна (сертификат её не содержит). Роль читает четыре
-- колонки реестра устройств — идентификатор, серийный номер (сверка с
-- заводским сертификатом), статус (BLOCKED) и организацию (повторный
-- выпуск привязанного запрещён) — и пишет только реестр сертификатов:
-- вставка выпущенного, отметка отзыва.
GRANT USAGE ON SCHEMA devices TO alveola_provisioner;
GRANT SELECT (device_id, serial_number, status, tenant_id) ON devices.devices TO alveola_provisioner;
CREATE POLICY provisioner_read ON devices.devices
    FOR SELECT TO alveola_provisioner
    USING (true);
GRANT SELECT, INSERT ON devices.device_certificates TO alveola_provisioner;
GRANT UPDATE (status, revocation_reason, revoked_at) ON devices.device_certificates TO alveola_provisioner;

-- +goose Down
DROP TABLE devices.device_certificates;
DROP POLICY provisioner_read ON devices.devices;
REVOKE ALL ON devices.devices FROM alveola_provisioner;
REVOKE USAGE ON SCHEMA devices FROM alveola_provisioner;
-- Роль не удаляется: она общая для кластера, и на неё ссылаются другие
-- базы (шаблон тестов, вторая база dev).
REVOKE alveola_provisioner FROM alveola;
