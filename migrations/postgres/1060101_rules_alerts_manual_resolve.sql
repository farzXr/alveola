-- +goose Up
-- R1.6.1 — ручное закрытие тревоги (FR-22d, US-506): кто закрыл
-- (resolved_by_user_id) и комментарий закрывшего (resolution_comment).
-- Сверка R0.10.6 (G2-29): закрывший хранится в строке тревоги, а не только
-- актором события AlertStateChanged — контракт отдаёт его в
-- Alert.resolvedByUserId карточки и журнала тревог, а событие до Gateway
-- не доходит. Имя колонки — как в контракте и monitoring_rules.proto
-- (resolved_by_user_id), а не closed_by_user_id диаграммы 10c/12.
--
-- Расширение существующей таблицы (00-conventions.md, раздел 10.2):
-- колонки без NOT NULL и без значения по умолчанию (у автоматически
-- закрытых и открытых тревог их нет); ограничения — NOT VALID, проверка —
-- миграцией 1060102.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE rules.alerts ADD COLUMN resolved_by_user_id uuid;
ALTER TABLE rules.alerts ADD COLUMN resolution_comment text;
-- Закрывший и комментарий — только у закрытой вручную; длина — как у
-- тела resolveAlert (3–500 символов).
ALTER TABLE rules.alerts ADD CONSTRAINT alerts_manual_resolution_check
    CHECK ((resolved_by_user_id IS NULL AND resolution_comment IS NULL)
        OR (resolution = 'MANUAL' AND resolved_by_user_id IS NOT NULL
            AND char_length(resolution_comment) BETWEEN 3 AND 500)) NOT VALID;

-- +goose Down
ALTER TABLE rules.alerts DROP CONSTRAINT alerts_manual_resolution_check;
ALTER TABLE rules.alerts DROP COLUMN resolution_comment;
ALTER TABLE rules.alerts DROP COLUMN resolved_by_user_id;
