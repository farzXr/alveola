-- +goose Up
-- R1.8.5 — выкат на партию пилота: остановка выката по ДОЛЕ отказов
-- (roadmap, раздел 4.2; R1.0.3, раздел 4.8). Порог доли отказов среди
-- устройств, завершивших обновление, max_failure_percent (1–100), рядом с
-- абсолютным порогом max_failures (R1.2.1): выкат на всю партию
-- останавливается по доле, а не по первому отказу.
--
-- Расширение существующей таблицы (00-conventions.md, раздел 10.2):
-- новая колонка без NOT NULL и значения по умолчанию (у выкатов R1.2.1
-- порога доли нет); ограничение — NOT VALID, проверка — миграцией
-- 1080502. max_failures остаётся NOT NULL: снятие NOT NULL — сжатие для
-- версии R1.2.1, которая читает колонку в целое число и в окне
-- сине-зелёного выката упала бы на NULL (squawk ban-drop-not-null);
-- «абсолютного порога нет» — его наибольшее значение (domain.NoFailureLimit).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- squawk-ignore prefer-bigint-over-int
ALTER TABLE devices.firmware_rollouts ADD COLUMN max_failure_percent integer;
ALTER TABLE devices.firmware_rollouts ADD CONSTRAINT firmware_rollouts_max_failure_percent_check
    CHECK (max_failure_percent BETWEEN 1 AND 100) NOT VALID;

-- И-10 tenant-isolation.md: роль выпуска меняет и порог доли.
GRANT UPDATE (max_failure_percent) ON devices.firmware_rollouts TO alveola_provisioner;

-- +goose Down
REVOKE UPDATE (max_failure_percent) ON devices.firmware_rollouts FROM alveola_provisioner;
ALTER TABLE devices.firmware_rollouts DROP CONSTRAINT firmware_rollouts_max_failure_percent_check;
ALTER TABLE devices.firmware_rollouts DROP COLUMN max_failure_percent;
