-- +goose Up
-- R0.8.1 — контактные каналы notifications.contact_channels
-- (06-data-contracts.md, раздел 4.1, CONTACT_CHANNELS и «Хранение адреса
-- — три поля вместо одного»; notifications.proto, ContactChannel; C4 L4
-- 10d/13-contact-channel-manager.puml; FR-28a, FR-28c, US-611).
--
-- Адрес хранится тремя производными и ни разу — открытым текстом:
--   address_ciphertext — шифротекст ключом организации (platform/crypto,
--     TenantKeys; формат 2): для отправки, расшифровывает только адаптер
--     канала в момент отправки;
--   address_hmac — имитовставка HMAC-SHA256 с ключом crypto.hmac_key: для
--     поиска дубликатов без расшифровки (простой хеш телефонного номера
--     обращается перебором, FR-28c);
--   address_masked — маска: для интерфейса и журнала доставки.
--
-- Канал EMAIL — адрес учётной записи (гарантированный канал, решение
-- Р-6): его заводит сам модуль по участнику организации, через API он не
-- добавляется (AddContactChannelRequest: «Email берётся из профиля IdP»).
--
-- Строки не удаляются: удаление канала пользователем — отзыв (REVOKED,
-- шифротекст стирается), строка остаётся целью ссылки журнала доставки
-- (notification_deliveries.channel_id, 0080103). Удаление строк — сага
-- удаления данных организации (FR-47, R1).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE notifications.contact_channels (
    channel_id          uuid        PRIMARY KEY,
    -- Владелец канала — пользователь платформы (tenants.users); без
    -- внешнего ключа — схема другого владельца (06, раздел 4.1).
    user_id             uuid        NOT NULL,
    tenant_id           uuid        NOT NULL,
    -- alveola.common.v1.Channel и PushProvider без префикса.
    channel             text        NOT NULL,
    push_provider       text,
    address_ciphertext  bytea       NOT NULL,
    address_hmac        bytea       NOT NULL,
    address_masked      text        NOT NULL,
    verification_status text        NOT NULL,
    -- Версия согласия (предупреждения о трансграничной передаче для push,
    -- NFR-COMPL-3), принятого пользователем при включении канала, и
    -- момент принятия (R0.8.6).
    consent_version     text,
    consent_at          timestamptz,
    verified_at         timestamptz,
    revoked_at          timestamptz,
    CONSTRAINT contact_channels_channel_check CHECK (channel IN ('EMAIL', 'PUSH', 'SMS')),
    CONSTRAINT contact_channels_push_provider_check CHECK (push_provider IN (
        'APNS', 'FCM', 'RUSTORE', 'HMS', 'WEBPUSH')),
    -- Провайдер — только у push и у push обязателен (06, раздел 4.1;
    -- FR-27a).
    CONSTRAINT contact_channels_push_provider_present_check CHECK (
        (channel = 'PUSH') = (push_provider IS NOT NULL)),
    CONSTRAINT contact_channels_verification_status_check CHECK (verification_status IN (
        'PENDING', 'VERIFIED', 'REVOKED')),
    CONSTRAINT contact_channels_verified_check CHECK (
        verification_status <> 'VERIFIED' OR verified_at IS NOT NULL),
    CONSTRAINT contact_channels_revoked_check CHECK (
        (verification_status = 'REVOKED') = (revoked_at IS NOT NULL)),
    -- Шифротекст стирается только у отозванного канала.
    CONSTRAINT contact_channels_ciphertext_check CHECK (
        verification_status = 'REVOKED' OR octet_length(address_ciphertext) > 0),
    CONSTRAINT contact_channels_hmac_check CHECK (octet_length(address_hmac) = 32),
    CONSTRAINT contact_channels_consent_check CHECK ((consent_version IS NULL) = (consent_at IS NULL))
);

-- Поиск дубликатов «есть ли уже такой канал у пользователя» (06, раздел
-- 4.1, address_hmac) и перечень каналов пользователя. Частичный: адрес
-- отозванного канала можно добавить снова.
CREATE UNIQUE INDEX contact_channels_active_key
    ON notifications.contact_channels (tenant_id, user_id, channel, address_hmac)
    WHERE verification_status <> 'REVOKED';

REVOKE ALL ON notifications.contact_channels FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON notifications.contact_channels TO alveola_app;

ALTER TABLE notifications.contact_channels ENABLE ROW LEVEL SECURITY;
ALTER TABLE notifications.contact_channels FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON notifications.contact_channels
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP TABLE notifications.contact_channels;
