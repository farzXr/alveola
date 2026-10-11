-- +goose Up
-- R1.4.4 — последние отказы обработки показаний устройства в консоли
-- поддержки (FR-34a, US-704; SupportDeviceView.recentFailures): роль
-- alveola_dlq_reader — новая строка И-11 реестра служебных доступов
-- (tenant-isolation.md, раздел 5). Строка И-7 обещала чтение
-- platform.failed_messages «только роли поддержки», вводимой консолью
-- (сверка R0.10.6, G1-81); до неё таблицу разбирал администратор базы.
--
-- Роль читает ЧЕТЫРЕ колонки: ключ сообщения (по нему сообщение
-- относится к устройству), исходный топик, класс отказа и момент — и ни
-- полезную нагрузку (шифротекст показаний), ни текст ошибки, ни
-- заголовки, ни организацию. RLS у таблицы нет (И-7), поэтому граница —
-- колоночные права.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_dlq_reader') THEN
        CREATE ROLE alveola_dlq_reader NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
END
$$;
-- +goose StatementEnd
GRANT alveola_dlq_reader TO alveola WITH INHERIT FALSE, SET TRUE;

GRANT USAGE ON SCHEMA platform TO alveola_dlq_reader;
GRANT SELECT (original_key, original_topic, failure_class, failed_at) ON platform.failed_messages TO alveola_dlq_reader;

-- +goose Down
REVOKE ALL ON platform.failed_messages FROM alveola_dlq_reader;
REVOKE USAGE ON SCHEMA platform FROM alveola_dlq_reader;
