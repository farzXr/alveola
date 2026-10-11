-- +goose Up
-- R0.10.8 — шаг «сжатие» (11-cicd-and-environments.md, раздел 3.1):
-- открытые колонки адреса удаляются после того, как Go-миграция 0100803
-- перенесла каждый адрес в шифротекст и имитовставку. Вместе с колонками
-- уходят их ограничения (users_email_check, users_email_present_check,
-- invitations_email_check, profiles_email_check) и индекс
-- invitations_pending_email_key по открытому адресу; уникальность
-- действующего приглашения держит invitations_pending_email_hmac_key
-- (0100802).
--
-- Сжатие — в том же выпуске, что расширение, а не через выпуск: до
-- R0.10.5 промышленной среды нет, а в staging синтетические данные, и
-- окно выката, в котором старые поды читают удалённую колонку, — ошибки
-- этих подов на время выката, а не потеря данных (R0.10.8, раздел 1).
--
-- Новые ограничения добавляются NOT VALID — без проверки строк под
-- блокировкой; проверка — миграцией 0100805 отдельной транзакцией.
-- Шифротекст и имитовставка есть у каждого участника, кроме
-- исключённого (анонимизация — R0.4.8), и у каждого приглашения.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- squawk-ignore ban-drop-column
ALTER TABLE tenants.users DROP COLUMN email;
ALTER TABLE tenants.users ADD CONSTRAINT users_email_sealed_check
    CHECK (status = 'REMOVED' OR (email_ciphertext IS NOT NULL AND email_hmac IS NOT NULL)) NOT VALID;

-- squawk-ignore ban-drop-column
ALTER TABLE tenants.invitations DROP COLUMN email;
ALTER TABLE tenants.invitations ADD CONSTRAINT invitations_email_sealed_check
    CHECK (email_ciphertext IS NOT NULL AND email_hmac IS NOT NULL) NOT VALID;

-- squawk-ignore ban-drop-column
ALTER TABLE profiles.profiles DROP COLUMN email;

-- +goose Down
-- Открытые адреса откатом не восстанавливаются: их больше нет нигде.
-- Колонки возвращаются пустыми, ограничения на шифротекст снимаются.
ALTER TABLE profiles.profiles ADD COLUMN email text;
ALTER TABLE tenants.invitations DROP CONSTRAINT invitations_email_sealed_check;
ALTER TABLE tenants.invitations ADD COLUMN email text;
ALTER TABLE tenants.users DROP CONSTRAINT users_email_sealed_check;
ALTER TABLE tenants.users ADD COLUMN email text;
