// Package redisx — клиент Redis по разделу redis конфигурации: общий у
// монолита и выделенных сервисов (R2.5.1).
package redisx

import (
	"github.com/redis/go-redis/v9"

	"alveola/internal/platform/config"
)

// New — клиент одного узла либо, при заданном redis.master_name, клиент
// Sentinel (R2.1.4; 13a-technology-stack.md, раздел 11.5): адрес главной
// реплики — у Sentinel, после переключения клиент переподключается к
// новой главной. Пароль Sentinel — тот же, что у узлов Redis. Чтение с
// ведомых не включается: сессии и коды подтверждения читаются сразу после
// записи, а репликация асинхронная.
func New(cfg config.Redis) redis.UniversalClient {
	if cfg.MasterName != "" {
		return redis.NewFailoverClient(&redis.FailoverOptions{
			MasterName: cfg.MasterName, SentinelAddrs: cfg.SentinelAddrs,
			SentinelPassword: cfg.Password.Reveal(), Password: cfg.Password.Reveal(), DB: cfg.DB,
		})
	}
	return redis.NewClient(&redis.Options{Addr: cfg.Addr, Password: cfg.Password.Reveal(), DB: cfg.DB})
}
