-- +goose Up
-- R0.10.8 — адрес учётной записи шифротекстом (FR-28c, US-611): шаг
-- «расширение» (11-cicd-and-environments.md, раздел 3.1). Адрес почты
-- участника (tenants.users), приглашённого (tenants.invitations) и
-- проекция адреса в профиле (profiles.profiles) хранились открытым
-- текстом, тогда как тот же адрес в notifications.contact_channels —
-- шифротекстом (R0.8.1): копия базы раскрывала контакты, которые FR-28c
-- требует хранить нечитаемыми.
--
-- Новые колонки:
--   email_ciphertext — адрес, зашифрованный ключом организации
--     (crypto.TenantKeys; связанные данные — метка поля и идентификатор
--     строки, crypto.Field);
--   email_hmac — имитовставка адреса с ключом платформы (crypto.hmac_key):
--     поиск участника по адресу при приглашении и уникальность
--     действующего приглашения на адрес. У профиля поиска по адресу нет —
--     только шифротекст.
--
-- Колонки допускают NULL: существующие строки заполняет Go-миграция
-- 0100803, открытые колонки удаляет 0100804. Ограничение NOT NULL у
-- tenants.invitations.email снимается: код R0.10.8 открытый адрес больше
-- не пишет.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE tenants.users
    ADD COLUMN email_ciphertext bytea,
    ADD COLUMN email_hmac       bytea;

ALTER TABLE tenants.invitations
    ADD COLUMN email_ciphertext bytea,
    ADD COLUMN email_hmac       bytea;

-- Снятие NOT NULL ломает только писателей, которые на него полагаются:
-- код до R0.10.8 адрес пишет всегда, код R0.10.8 — никогда.
-- squawk-ignore ban-drop-not-null
ALTER TABLE tenants.invitations ALTER COLUMN email DROP NOT NULL;

ALTER TABLE profiles.profiles ADD COLUMN email_ciphertext bytea;

-- +goose Down
ALTER TABLE profiles.profiles DROP COLUMN email_ciphertext;
ALTER TABLE tenants.invitations ALTER COLUMN email SET NOT NULL;
ALTER TABLE tenants.invitations DROP COLUMN email_hmac, DROP COLUMN email_ciphertext;
ALTER TABLE tenants.users DROP COLUMN email_hmac, DROP COLUMN email_ciphertext;
