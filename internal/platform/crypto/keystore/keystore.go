// Package keystore собирает хранилище ключей организаций по разделу crypto
// конфигурации: общая сборка монолита и выделенных сервисов (R2.5.1).
package keystore

import (
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/baokeys"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/openbao"
	"alveola/internal/platform/pg"
)

// Vault — ключи организаций в OpenBao (crypto.keystore = openbao, R2.1.4;
// G5-19) с чтением ещё не перенесённых из platform.tenant_keys; при
// postgres — nil.
func Vault(cfg config.Config, pool *pg.Pool) (*baokeys.Store, error) {
	if cfg.Crypto.KeyStore != "openbao" {
		return nil, nil
	}
	c, err := openbao.New(cfg.OpenBao)
	if err != nil {
		return nil, err
	}
	return baokeys.New(c.KV(cfg.OpenBao.KeysMount), pgkeys.New(pool)), nil
}

// TenantKeys — ключи организаций (R0.8.1): конвертное шифрование
// персональных данных организации под мастер-ключом crypto.master_key;
// обёрнутые ключи — platform.tenant_keys, при vault — OpenBao (R2.1.4).
func TenantKeys(cfg config.Config, pool *pg.Pool, vault *baokeys.Store) (*crypto.TenantKeys, error) {
	if vault != nil {
		return crypto.TenantKeysFromConfig(cfg.Crypto, vault)
	}
	return crypto.TenantKeysFromConfig(cfg.Crypto, pgkeys.New(pool))
}
