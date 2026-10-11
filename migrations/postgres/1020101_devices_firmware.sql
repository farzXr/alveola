-- +goose Up
-- R1.2.1 — сервер обновления прошивки по воздуху (FR-19b, US-307; решение
-- ОВ-10, R1.0.3, разделы 4.5–4.8): опубликованные выпуски, выкаты по
-- группам устройств и состояние обновления каждого устройства. Сами
-- образы — в объектном хранилище (бакет firmware.bucket; C4 L2 09b,
-- object_storage: «подписанные образы прошивок»), в таблицах — только
-- сведения о них.
--
-- tenant_id в таблицах нет: прошивка — свойство устройства, а не
-- организации, и обновляется одинаково у привязанных и непривязанных
-- устройств (как реестр сертификатов, R1.1.3). RLS не применяется
-- (06-data-contracts.md, раздел 4.3); рабочей роли таблицы недоступны,
-- пишет их роль выпуска alveola_provisioner (строка И-10 реестра
-- служебных доступов расширена: обслуживание устройства без контекста
-- организации).

-- Числовые колонки — integer, а не bigint: значения ограничены CHECK
-- (части версии, secure_version 0–16, размер до 3 МБ, доля 0–100, порог
-- и попытки), и переполнение 32 бит невозможно по построению.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- Выпуски. Версия и secure_version — из описания приложения в образе
-- (esp_app_desc_t), а не из слов публикующего; подпись Secure Boot v2
-- проверена сервером при публикации (alveola firmware publish).
CREATE TABLE devices.firmware_releases (
    release_id        uuid        PRIMARY KEY,
    -- PROJECT_VER образа: MAJOR.MINOR.PATCH, каждая часть — без
    -- ведущих нулей (domain.ParseVersion).
    version           text        NOT NULL,
    -- Числа версии для сравнения в запросах: строковое сравнение
    -- поставило бы 0.10.0 ниже 0.9.0.
    -- squawk-ignore prefer-bigint-over-int
    version_major     integer     NOT NULL,
    -- squawk-ignore prefer-bigint-over-int
    version_minor     integer     NOT NULL,
    -- squawk-ignore prefer-bigint-over-int
    version_patch     integer     NOT NULL,
    -- secure_version образа (anti-rollback, eFuse 16 бит).
    -- squawk-ignore prefer-bigint-over-int
    secure_version    integer     NOT NULL,
    -- SHA-256 файла образа, размер и ключ объекта в бакете.
    sha256            text        NOT NULL,
    -- squawk-ignore prefer-bigint-over-int
    size_bytes        integer     NOT NULL,
    object_key        text        NOT NULL,
    -- SHA-256 открытого ключа подписи (как в digests.txt выпуска): каким
    -- ключом подписан образ — основным или резервным (R1.0.3, 4.6.2).
    signer_key_digest text        NOT NULL,
    idf_version       text        NOT NULL,
    published_at      timestamptz NOT NULL,
    CONSTRAINT firmware_releases_version_key UNIQUE (version),
    CONSTRAINT firmware_releases_version_parts_key UNIQUE (version_major, version_minor, version_patch),
    CONSTRAINT firmware_releases_version_check CHECK (
        version = version_major || '.' || version_minor || '.' || version_patch
        AND version_major >= 0 AND version_minor >= 0 AND version_patch >= 0),
    CONSTRAINT firmware_releases_secure_version_check CHECK (secure_version BETWEEN 0 AND 16),
    -- Прикладная партиция — 3 МБ (partitions.csv, R1.0.3, раздел 4.3).
    CONSTRAINT firmware_releases_size_check CHECK (size_bytes > 0 AND size_bytes <= 3145728),
    CONSTRAINT firmware_releases_hex_check CHECK (
        sha256 ~ '^[0-9a-f]{64}$' AND signer_key_digest ~ '^[0-9a-f]{64}$')
);

-- Выкаты: выпуск, доля парка и порог отказов, после которого выкат
-- останавливается сам.
CREATE TABLE devices.firmware_rollouts (
    rollout_id   uuid        PRIMARY KEY,
    release_id   uuid        NOT NULL REFERENCES devices.firmware_releases (release_id),
    state        text        NOT NULL,
    -- Доля парка по корзине устройства (domain.Bucket): 0 — только
    -- явная группа.
    -- squawk-ignore prefer-bigint-over-int
    percent      integer     NOT NULL,
    -- squawk-ignore prefer-bigint-over-int
    max_failures integer     NOT NULL,
    pause_reason text,
    created_at   timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL,
    CONSTRAINT firmware_rollouts_state_check CHECK (state IN ('RUNNING', 'PAUSED', 'COMPLETED', 'CANCELLED')),
    CONSTRAINT firmware_rollouts_percent_check CHECK (percent BETWEEN 0 AND 100),
    CONSTRAINT firmware_rollouts_max_failures_check CHECK (max_failures >= 1),
    -- Причина есть ровно у остановленного выката.
    CONSTRAINT firmware_rollouts_pause_check CHECK (
        (state = 'PAUSED') = (pause_reason IS NOT NULL)
        AND pause_reason IN ('MANUAL', 'FAILURE_THRESHOLD'))
);

-- Активен не больше одного выката: устройство не должно получать то одну,
-- то другую версию от двух выкатов сразу.
CREATE UNIQUE INDEX firmware_rollouts_active_key ON devices.firmware_rollouts ((true))
    WHERE state IN ('RUNNING', 'PAUSED');

-- Явная группа выката: устройство-образец, группа OTA партии (R1.0.3,
-- раздел 4.8). Ссылка на устройство — внутрисхемный внешний ключ.
CREATE TABLE devices.firmware_rollout_devices (
    rollout_id uuid NOT NULL REFERENCES devices.firmware_rollouts (rollout_id),
    device_id  uuid NOT NULL REFERENCES devices.devices (device_id),
    PRIMARY KEY (rollout_id, device_id)
);

-- Состояние обновления устройства: последняя сообщённая версия и итог
-- участия в последнем выкате. Строка появляется при первой проверке
-- обновления устройством.
CREATE TABLE devices.device_firmware (
    device_id        uuid        PRIMARY KEY REFERENCES devices.devices (device_id),
    reported_version text        NOT NULL,
    reported_at      timestamptz NOT NULL,
    rollout_id       uuid        REFERENCES devices.firmware_rollouts (rollout_id),
    state            text,
    -- squawk-ignore prefer-bigint-over-int
    attempts         integer     NOT NULL DEFAULT 0,
    last_error       text,
    updated_at       timestamptz NOT NULL,
    CONSTRAINT device_firmware_state_check CHECK (state IN ('OFFERED', 'SUCCEEDED', 'FAILED', 'ROLLED_BACK')),
    -- Состояние есть ровно у устройства, участвовавшего в выкате.
    CONSTRAINT device_firmware_rollout_check CHECK ((rollout_id IS NULL) = (state IS NULL)),
    CONSTRAINT device_firmware_attempts_check CHECK (attempts >= 0),
    -- Версия и текст ошибки попадают в журналы и вывод подкоманды.
    CONSTRAINT device_firmware_text_check CHECK (
        length(reported_version) <= 64 AND (last_error IS NULL OR length(last_error) <= 200))
);

-- Сводка выката (alveola firmware rollout status) и порог отказов.
CREATE INDEX device_firmware_rollout_idx ON devices.device_firmware (rollout_id, state);

REVOKE ALL ON devices.firmware_releases, devices.firmware_rollouts, devices.firmware_rollout_devices,
    devices.device_firmware FROM PUBLIC;

-- И-10 (tenant-isolation.md, раздел 5): обслуживание устройства без
-- контекста организации. Выпуски не изменяются и не удаляются (запрет
-- понижения сравнивает с каждым опубликованным); выкаты меняют
-- состояние, долю и порог; явная группа только пополняется; состояние
-- устройства — вставка и изменение.
GRANT SELECT, INSERT ON devices.firmware_releases TO alveola_provisioner;
GRANT SELECT, INSERT ON devices.firmware_rollouts TO alveola_provisioner;
GRANT UPDATE (state, percent, max_failures, pause_reason, updated_at) ON devices.firmware_rollouts TO alveola_provisioner;
GRANT SELECT, INSERT ON devices.firmware_rollout_devices TO alveola_provisioner;
GRANT SELECT, INSERT ON devices.device_firmware TO alveola_provisioner;
GRANT UPDATE (reported_version, reported_at, rollout_id, state, attempts, last_error, updated_at)
    ON devices.device_firmware TO alveola_provisioner;

-- +goose Down
DROP TABLE devices.device_firmware;
DROP TABLE devices.firmware_rollout_devices;
DROP TABLE devices.firmware_rollouts;
DROP TABLE devices.firmware_releases;
