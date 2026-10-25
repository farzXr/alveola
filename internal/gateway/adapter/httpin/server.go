// Package httpin — входящий HTTP Gateway (C4 L4 10a/01-http-server.puml,
// 10a/10-rest-handlers.puml): реализация строгого интерфейса,
// порождённого oapi-codegen из alveola-api.yaml (api.StrictServerInterface),
// и регистрация его маршрутов на слушателе клиентского API.
package httpin

import (
	"context"

	"alveola/api"
	adminport "alveola/internal/admin/port"
	deviceport "alveola/internal/device/identity/port"
	provisioningport "alveola/internal/device/provisioning/port"
	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/gateway/app/session"
	"alveola/internal/gateway/app/support"
	identityport "alveola/internal/identity/port"
	monitoringport "alveola/internal/monitoring/port"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// Server — обработчики операций клиентского API. Встраивает
// Unimplemented (unimplemented.gen.go): операция, метод которой объявлен
// здесь, обслуживается; остальные отвечают «операции нет»
// (00-conventions.md, раздел 14). Обработчик — тонкий адаптер: сверка
// организации, вызов порта модуля, перевод ответа в типы контракта.
type Server struct {
	Unimplemented
	telemetry aggregationport.TelemetryAggregation
	tenants   tenantport.Tenant
	devices   deviceport.DeviceRegistry
	runtime   runtimeport.DeviceRuntime
	rules     monitoringport.MonitoringRules
	// provisioning — отзыв сертификатов устройств (R1.6.2).
	provisioning provisioningport.DeviceProvisioning
	// notifications — контактные каналы Notifications (R0.8.1).
	notifications notificationport.Notifications
	// webPushKey — публичный ключ VAPID; пусто — push выключен (R0.8.6).
	webPushKey string
	// pushProviders — подключённые провайдеры push (R2.7.3).
	pushProviders []notificationport.PushProvider
	authz         authz.Authorizer
	sessions      *session.Manager
	confirmer     Confirmer
	// support — операции консоли поддержки (R1.4); только на слушателе
	// консоли.
	support *support.Console
	// exportLinks — ссылки на архивы выгрузки (R1.5.2); nil — хранилище
	// архивов не подключено.
	exportLinks ExportLinks
	// clock — время проверки давности второго фактора (R1.5.3).
	clock clock.Clock
	// identity — настройки федерации корпоративного провайдера (R1.8.3).
	identity identityport.Identity
	// activity — журнал действий организации (R2.7.1).
	activity adminport.ActivityLog
}

var _ api.StrictServerInterface = (*Server)(nil)

// Confirmer — подтверждение адреса владельца по утверждению
// email_verified (tenantctx.Binder.ConfirmIfVerified, R0.4.3).
type Confirmer interface {
	ConfirmIfVerified(ctx context.Context, p authn.Principal)
}

// Deps — порты модулей и компоненты Gateway, которые нужны обработчикам.
type Deps struct {
	Telemetry aggregationport.TelemetryAggregation
	Tenants   tenantport.Tenant
	// Devices — реестр устройств: привязка и карточки (R0.5.2).
	Devices deviceport.DeviceRegistry
	// Runtime — состояние связи устройств (R0.5.5).
	Runtime runtimeport.DeviceRuntime
	// Monitoring — правила и тревоги Monitoring & Rules (R0.7).
	Monitoring monitoringport.MonitoringRules
	// Provisioning — отзыв сертификатов устройств организацией (R1.6.2);
	// nil — точка входа устройств выключена (provisioning.addr), отзыв
	// отвечает 503.
	Provisioning provisioningport.DeviceProvisioning
	// Notifications — контактные каналы модуля Notifications (R0.8.1).
	Notifications notificationport.Notifications
	// WebPushPublicKey — публичный ключ VAPID сервера приложения Web Push
	// (webpush.vapid_public_key); пусто — канал push выключен (R0.8.6).
	WebPushPublicKey string
	// PushProviders — провайдеры push, подключённые на сервере (R2.7.3):
	// getPushConfig.providers. nil — только Web Push, если задан его ключ.
	PushProviders []notificationport.PushProvider
	// Authz — решения о доступе (platform/authz): право операции из
	// x-required-permission контракта проверяется на каждый запрос.
	Authz authz.Authorizer
	// Sessions — сессии BFF; nil — вход через BFF выключен.
	Sessions  *session.Manager
	Confirmer Confirmer
	// Support — операции консоли поддержки (R1.4); задаётся только
	// серверу слушателя консоли (http.support_addr).
	Support *support.Console
	// ExportLinks — подписанные ссылки на архивы выгрузки данных
	// организации (R1.5.2); nil — datalifecycle.bucket не задан.
	ExportLinks ExportLinks
	// Clock — часы проверки второго фактора (R1.5.3); nil — системные.
	Clock clock.Clock
	// Identity — Identity & Access: настройки федерации корпоративного
	// провайдера идентификации (R1.8.3); nil — операции отвечают 503.
	Identity identityport.Identity
	// Activity — журнал действий организации модуля admin (R2.7.1); nil —
	// операция listActivityLog отвечает 503.
	Activity adminport.ActivityLog
}

// NewServer собирает обработчики над портами модулей.
func NewServer(d Deps) *Server {
	s := &Server{telemetry: d.Telemetry, tenants: d.Tenants, devices: d.Devices, runtime: d.Runtime,
		rules: d.Monitoring, provisioning: d.Provisioning, notifications: d.Notifications, webPushKey: d.WebPushPublicKey,
		pushProviders: d.PushProviders, authz: d.Authz,
		sessions:  d.Sessions,
		confirmer: d.Confirmer, support: d.Support, exportLinks: d.ExportLinks, clock: d.Clock, identity: d.Identity,
		activity: d.Activity}
	if s.clock == nil {
		s.clock = clock.System{}
	}
	return s
}
