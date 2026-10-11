-- Исходящая таблица-образец testkit.outbox (R0.2.8). Существует ТОЛЬКО в
-- базах тестов: testkit создаёт её в шаблоне после tenant_probe.sql
-- (имя файла задаёт порядок: схема testkit создаётся там).
--
-- Таблица создаётся той же функцией platform.create_outbox, которой
-- миграции модулей создают tenants.outbox, devices.outbox и rules.outbox.
-- На ней пакет platform/outbox проверяется до появления модулей, а набор
-- изоляции — шаблон защиты (RLS, политики И-3): мутации
-- scripts/mutate-isolation.sh меняют тело функции в миграции
-- 0020801_platform_outbox.sql, и эта таблица их отражает.

SELECT platform.create_outbox('testkit');
