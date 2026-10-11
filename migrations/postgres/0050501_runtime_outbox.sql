-- +goose Up
-- R0.5.5 — Device Runtime: исходящая таблица runtime.outbox для
-- device.status.changed (06-data-contracts.md, раздел 3.4) и роль засева
-- индекса обхода alveola_liveness_seeder (tenant-isolation.md, строка
-- И-8; C4 L4 10h/03, seedRule; NFR-PERF-3).
--
-- Состояние связи модуль хранит в Redis (00-conventions.md, раздел 2.1:
-- у Device Runtime схемы PostgreSQL нет), а событие обязано идти через
-- исходящую таблицу (00-conventions.md, раздел 11.2). Как у конвейера
-- приёма (ingestion, R0.3.4), у модуля на R0–R1 — схема только с
-- исходящей таблицей: писать в devices.outbox модуля device/identity он
-- не вправе (06, раздел 4.2: в схему пишет только её владелец). Команды
-- устройствам (R1.2.3) лягут в эту же схему.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE SCHEMA runtime;
REVOKE ALL ON SCHEMA runtime FROM PUBLIC;
GRANT USAGE ON SCHEMA runtime TO alveola_app;

SELECT platform.create_outbox('runtime');

-- И-8: засев индекса обхода. Хранилище состояний не резервируется, и при
-- его утрате индекс пуст: устройство, замолчавшее во время утраты, иначе
-- не обнаружилось бы никогда — признаков от него больше не будет, а в
-- индекс запись попадает только по признаку. Роль читает ТОЛЬКО
-- привязанные устройства и ТОЛЬКО четыре колонки: ни помещения, ни
-- серийного номера, ни данных организации.
GRANT USAGE ON SCHEMA devices TO alveola_liveness_seeder;
GRANT SELECT (device_id, tenant_id, site_id, status) ON devices.devices TO alveola_liveness_seeder;
CREATE POLICY liveness_seed ON devices.devices
    FOR SELECT TO alveola_liveness_seeder
    USING (tenant_id IS NOT NULL);

-- +goose Down
DROP POLICY liveness_seed ON devices.devices;
REVOKE SELECT ON devices.devices FROM alveola_liveness_seeder;
REVOKE USAGE ON SCHEMA devices FROM alveola_liveness_seeder;
DROP TABLE runtime.outbox;
DROP SCHEMA runtime;
