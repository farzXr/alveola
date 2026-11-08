// Package assembly — сборка модуля Identity & Access, общая у монолита и
// сервиса identity (R2.5.6): профили пользователей, восстановление доступа,
// федерация корпоративного провайдера идентификации и подписка
// tenant.member.changed — через административный API Keycloak. cmd/ решает,
// какой процесс её запускает; состав один.
package assembly

import (
	"log/slog"

	identitybus "alveola/internal/identity/adapter/bus"
	"alveola/internal/identity/adapter/idp"
	identityrepo "alveola/internal/identity/adapter/repo"
	identityapp "alveola/internal/identity/app"
	"alveola/internal/identity/app/offboarding"
	"alveola/internal/identity/app/onboarding"
	"alveola/internal/identity/app/profiles"
	"alveola/internal/identity/app/recovery"
	"alveola/internal/identity/app/sso"
	identitydomain "alveola/internal/identity/domain"
	"alveola/internal/identity/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/flags"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
)

// KafkaPrincipal — принципал контекста в Kafka (deploy/staging/kafka-users.yaml):
// чтение tenant.member.changed, группы с префиксом identity.
const KafkaPrincipal = "identity"

// Keycloak — административный API управляемой области (R0.4.3): один
// клиент (и один кэш токена сервисной учётной записи) на модуль.
func Keycloak(cfg config.Config) (*idp.KeycloakAdmin, error) { return idp.New(cfg.KeycloakAdmin, nil) }

// Recovery — восстановление доступа (R0.4.5): очередь запросов, цикл
// обработки которой запускает процесс. После смены пароля Keycloak
// возвращает пользователя на loginURL — вход веб-клиента.
func Recovery(cfg config.Config, kc *idp.KeycloakAdmin, loginURL string, logger *slog.Logger) *recovery.Service {
	return recovery.New(kc, cfg.OIDC.ClientID, loginURL, logger)
}

// Identity — порт модуля: профили пользователей (R0.4.3; адрес —
// шифротекстом ключом организации, R0.10.8), восстановление доступа
// (R0.4.5), удаление учётных записей и профилей организации (R1.5.3),
// федерация корпоративного провайдера (R1.8.3): регистрация провайдера
// организации в управляемом realm и допуск входа по признаку corporate-sso
// (flagd) и тарифу — тариф у модуля tenant (в монолите в процессе, в
// сервисе — gRPC). Метаданные провайдера по http:// — только в dev.
func Identity(cfg config.Config, pool *pg.Pool, keys *crypto.TenantKeys, rec *recovery.Service, kc *idp.KeycloakAdmin,
	tenants sso.Tenants, features flags.Flags, clk clock.Clock, logger *slog.Logger) port.Identity {
	federation := sso.New(sso.Deps{
		Pool: pool, Repo: identityrepo.NewSSORepo(), Broker: kc, Flags: features, Tenants: tenants, Clock: clk,
		Logger: logger, PublicBaseURL: cfg.HTTP.PublicBaseURL, AllowHTTPMetadata: cfg.App.Env == "dev",
	})
	emails := crypto.NewField(keys, nil, identitydomain.EmailField)
	return identityapp.New(pool, identityrepo.NewProfileRepo(), emails, rec, kc, clk).WithSSO(federation)
}

// Members — подписчик tenant.member.changed: привязка учётной записи к
// организации и письмо подтверждения адреса при добавлении участника
// (R0.4.3), отключение учётной записи и обезличивание профиля при
// исключении (R0.4.8). Регистрируется до запуска шины.
func Members(cfg config.Config, pool *pg.Pool, kc *idp.KeycloakAdmin, bus msgbus.Subscriber, loginURL string,
	clk clock.Clock, logger *slog.Logger) (*identitybus.Members, error) {
	onb := onboarding.New(kc, cfg.OIDC.ClientID, loginURL, logger)
	off := offboarding.New(kc, profiles.New(pool, identityrepo.NewProfileRepo(), nil, clk), logger)
	members := identitybus.NewMembers(onb, off)
	if err := bus.Subscribe(members.Subscription()); err != nil {
		return nil, err
	}
	return members, nil
}
