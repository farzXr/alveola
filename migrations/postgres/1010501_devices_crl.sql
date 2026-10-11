-- +goose Up
-- R1.1.5 — точка публикации списка отзыва устройств (C4 L4
-- 10f/05-crl-publisher.puml, ArtifactStore): последний список, полученный
-- приложением от step-ca. Брокер забирает список у приложения (адрес
-- crlDistributionPoints операционного сертификата — служебный слушатель
-- serve), а не у центра: у центра одна реплика, а без списка брокер
-- отказывает ВСЕМ подключениям устройств (проверено на EMQX 5.8.6).
-- Таблица нужна, чтобы реплика, перезапущенная при недоступном центре,
-- продолжала отдавать последний список до его nextUpdate (24 ч).
--
-- Одна строка (id = 1): у центра устройств один промежуточный центр и
-- один список. Список — открытые данные (подписан центром), секретов в
-- таблице нет.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE devices.device_crl (
    id          bigint      PRIMARY KEY DEFAULT 1,
    crl_der     bytea       NOT NULL,
    -- Номер списка (cRLNumber): сохраняется только список с номером не
    -- меньше сохранённого — реплика с устаревшим ответом центра не
    -- откатывает список назад.
    crl_number  numeric     NOT NULL,
    this_update timestamptz NOT NULL,
    next_update timestamptz NOT NULL,
    -- Когда список получен от центра: возраст публикации.
    fetched_at  timestamptz NOT NULL,
    CONSTRAINT device_crl_single_check CHECK (id = 1),
    CONSTRAINT device_crl_number_check CHECK (crl_number >= 0),
    CONSTRAINT device_crl_update_check CHECK (next_update > this_update)
);

REVOKE ALL ON devices.device_crl FROM PUBLIC;

-- И-10 (tenant-isolation.md, раздел 5): список ведёт модуль выпуска под
-- той же ролью, что реестр сертификатов, — без контекста организации:
-- список общий для всех устройств.
GRANT SELECT, INSERT, UPDATE ON devices.device_crl TO alveola_provisioner;

-- +goose Down
DROP TABLE devices.device_crl;
