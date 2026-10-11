-- +goose Up
-- R1.1.6 — ротация операционного сертификата (FR-17c; C4 L4
-- 10f/03-rotation-handler.puml; 10f/00-certificate-lifecycle.puml):
-- колонки реестра devices.device_certificates для окна перекрытия и для
-- подтверждения применения нового сертификата. Расширение существующей
-- таблицы (00-conventions.md, раздел 10.2): только колонки без NOT NULL и
-- без значений по умолчанию; сжатия нет.
--
--   superseded_by      — сертификат, выпущенный взамен этого при ротации
--                        (связь «замещающий сертификат», 10f/03,
--                        idempotencyRule): повтор ротации тем же ключом
--                        возвращает его, а не выпускает второй;
--   supersede_deadline — конец окна перекрытия: до него прежний
--                        сертификат в состоянии PENDING_SUPERSEDE
--                        действует, после — задание отзывает его с
--                        причиной SUPERSEDED (10f/03, step5OwnerRule);
--                        подтверждение нового сертификата переносит срок
--                        на момент подтверждения;
--   certificate_md5    — MD5 сертификата (DER): так брокер называет
--                        сертификат сессии (mqtt.peer_cert_as_username =
--                        md5, deploy/emqx/emqx.conf), и по нему
--                        авторизационный hook узнаёт сертификат
--                        публикации — ISSUED → ACTIVE и подтверждение
--                        ротации. Не средство защиты: сертификат уже
--                        проверен TLS, MD5 лишь находит его в реестре.
--
-- Строки, выпущенные до задачи, MD5 не получают (перенос данных — только
-- Go-миграцией пакетами, а функционально он не нужен): их сертификат
-- остаётся ISSUED до ротации, а ротация находит его по серийному номеру.
-- Индекс по MD5 — отдельной миграцией 1010602 (CONCURRENTLY вне
-- транзакции).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE devices.device_certificates
    ADD COLUMN superseded_by uuid,
    ADD COLUMN supersede_deadline timestamptz,
    ADD COLUMN certificate_md5 text;

-- И-10: роль выпуска отмечает прежний сертификат ожидающим замещения.
-- Вставка (с certificate_md5) — табличным правом INSERT из 1010301.
GRANT UPDATE (superseded_by, supersede_deadline) ON devices.device_certificates TO alveola_provisioner;

-- +goose Down
REVOKE UPDATE (superseded_by, supersede_deadline) ON devices.device_certificates FROM alveola_provisioner;
ALTER TABLE devices.device_certificates
    DROP COLUMN certificate_md5,
    DROP COLUMN supersede_deadline,
    DROP COLUMN superseded_by;
