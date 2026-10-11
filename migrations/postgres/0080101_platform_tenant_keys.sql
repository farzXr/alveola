-- +goose Up
-- R0.8.1 — ключи организаций platform.tenant_keys: конвертное шифрование
-- персональных данных организации (FR-28c; 08-threat-model-and-data-protection.md,
-- M-53, M-73; задел FR-47a и US-707 — R1.5.4).
--
-- Иерархия: мастер-ключ платформы (crypto.master_key) → ключ организации
-- (AES-256, случайный) → шифротекст поля (platform/crypto, TenantKeys).
-- Ключ организации хранится только обёрнутым мастер-ключом. Строка на
-- версию: ротация ключа — новая версия, прежние остаются для чтения
-- значений, зашифрованных ими (номер версии — в заголовке шифротекста).
--
-- Таблица — платформенная (её ведёт platform/crypto, а не модуль), но
-- строки принадлежат организациям: RLS по tenant_id, как у предметных
-- таблиц. Рабочая роль только читает и вставляет: изменить или удалить
-- ключ приложение не может. Уничтожение ключа при удалении данных
-- организации — отдельная операция с записью в журнал аудита (R1.5.4).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE platform.tenant_keys (
    -- Ссылка на tenants.tenants — без внешнего ключа: схема другого
    -- владельца (06-data-contracts.md, раздел 4.1), а ключ переживает
    -- строку организации до завершения саги удаления данных (FR-47).
    tenant_id   uuid        NOT NULL,
    -- squawk-ignore prefer-bigint-over-int
    version     integer     NOT NULL,
    -- Ключ организации, зашифрованный мастер-ключом (AES-256-GCM, формат
    -- 1 platform/crypto; связанные данные — организация и версия).
    wrapped_key bytea       NOT NULL,
    -- Отпечаток мастер-ключа (crypto.KEKID): какие строки ещё обёрнуты
    -- прежним мастер-ключом при его ротации.
    kek_id      text        NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT tenant_keys_pkey PRIMARY KEY (tenant_id, version),
    CONSTRAINT tenant_keys_version_check CHECK (version > 0)
);

REVOKE ALL ON platform.tenant_keys FROM PUBLIC;
GRANT SELECT, INSERT ON platform.tenant_keys TO alveola_app;

ALTER TABLE platform.tenant_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.tenant_keys FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON platform.tenant_keys
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP TABLE platform.tenant_keys;
