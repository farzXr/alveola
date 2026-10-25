package httpin

import (
	"strings"

	rl "alveola/internal/gateway/app/ratelimit"
)

// rateClasses — класс каждой операции контракта для ограничения частоты
// (R1.3.11; 05-api-contracts-overview.md, раздел 2.11: «классификация
// операции задаётся в описании маршрута; операция без указания класса
// считается дорогой»). Ключ — шаблон маршрута mux без префикса BaseURL.
// TestRateClasses_EveryOperation сверяет перечень с маршрутами
// порождённого сервера: операция, появившаяся в контракте, без строки
// здесь роняет тест — и до исправления считается дорогой.
var rateClasses = map[string]rl.Class{
	// Анонимные пути (общее ведро по адресу и подсети /24): вход BFF,
	// регистрация организации и приём приглашения — у субъекта
	// ещё нет организации (13a, раздел 11.3), состояние платформы —
	// публичная страница.
	"GET /auth/callback":               rl.ClassAnonymous, // completeLogin
	"GET /auth/login":                  rl.ClassAnonymous, // startLogin
	"POST /invitations/{token}/accept": rl.ClassAnonymous, // acceptInvitation
	"POST /organizations":              rl.ClassAnonymous, // createOrganization
	"GET /status":                      rl.ClassAnonymous, // getPlatformStatus
	// Дорогие операции (суточный предел организации либо, без
	// организации в маршруте, пользователя на операцию):
	// выгрузки данных (10a/08, expensiveClassRule). Просмотр истории
	// показаний — обычная операция: окно и разрешение ограничены
	// контрактом (FR-25, maxPoints), а выгрузка истории — операция
	// выгрузки данных организации.
	"POST /me/export": rl.ClassExpensive, // exportOwnData
	"POST /organizations/{orgId}/data-requests": rl.ClassExpensive, // createDataRequest
	// Обычные операции (предел организации в секунду). Операции без
	// организации в маршруте (GET /me, выход, удаление своего профиля)
	// ограничиваются по пользователю с пределами наименьшего тарифа.
	"POST /auth/logout":                                                     rl.ClassNormal, // logout
	"DELETE /me":                                                            rl.ClassNormal, // deleteOwnProfile
	"GET /me":                                                               rl.ClassNormal, // getCurrentUser
	"GET /me/data-requests/{requestId}":                                     rl.ClassNormal, // getOwnDataRequest
	"GET /organizations/{orgId}":                                            rl.ClassNormal, // getOrganization
	"GET /organizations/{orgId}/alerts":                                     rl.ClassNormal, // listAlerts
	"GET /organizations/{orgId}/alerts/{alertId}":                           rl.ClassNormal, // getAlert
	"POST /organizations/{orgId}/alerts/{alertId}/ack":                      rl.ClassNormal, // acknowledgeAlert
	"POST /organizations/{orgId}/alerts/{alertId}/resolve":                  rl.ClassNormal, // resolveAlert
	"GET /organizations/{orgId}/audit-log":                                  rl.ClassNormal, // listActivityLog
	"GET /organizations/{orgId}/data-requests":                              rl.ClassNormal, // listDataRequests
	"GET /organizations/{orgId}/data-requests/{requestId}":                  rl.ClassNormal, // getDataRequest
	"GET /organizations/{orgId}/devices":                                    rl.ClassNormal, // listDevices
	"POST /organizations/{orgId}/devices":                                   rl.ClassNormal, // bindDevice
	"GET /organizations/{orgId}/devices/status":                             rl.ClassNormal, // getDevicesStatus
	"DELETE /organizations/{orgId}/devices/{deviceId}":                      rl.ClassNormal, // unbindDevice
	"GET /organizations/{orgId}/devices/{deviceId}":                         rl.ClassNormal, // getDevice
	"PATCH /organizations/{orgId}/devices/{deviceId}":                       rl.ClassNormal, // updateDevice
	"POST /organizations/{orgId}/devices/{deviceId}/certificate/revoke":     rl.ClassNormal, // revokeDeviceCertificateByReason
	"GET /organizations/{orgId}/devices/{deviceId}/commands":                rl.ClassNormal, // listDeviceCommands
	"POST /organizations/{orgId}/devices/{deviceId}/commands":               rl.ClassNormal, // createDeviceCommand
	"GET /organizations/{orgId}/devices/{deviceId}/commands/{commandId}":    rl.ClassNormal, // getDeviceCommand
	"DELETE /organizations/{orgId}/devices/{deviceId}/site":                 rl.ClassNormal, // detachDeviceFromSite
	"PUT /organizations/{orgId}/devices/{deviceId}/site":                    rl.ClassNormal, // assignDeviceToSite
	"GET /organizations/{orgId}/devices/{deviceId}/status":                  rl.ClassNormal, // getDeviceStatus
	"GET /organizations/{orgId}/devices/{deviceId}/telemetry/history":       rl.ClassNormal, // getTelemetryHistory
	"GET /organizations/{orgId}/invitations":                                rl.ClassNormal, // listInvitations
	"POST /organizations/{orgId}/invitations":                               rl.ClassNormal, // createInvitation
	"DELETE /organizations/{orgId}/invitations/{invitationId}":              rl.ClassNormal, // revokeInvitation
	"GET /organizations/{orgId}/invoices":                                   rl.ClassNormal, // listInvoices
	"GET /organizations/{orgId}/members":                                    rl.ClassNormal, // listMembers
	"DELETE /organizations/{orgId}/members/{userId}":                        rl.ClassNormal, // removeMember
	"PATCH /organizations/{orgId}/members/{userId}":                         rl.ClassNormal, // updateMemberRole
	"GET /organizations/{orgId}/notifications/channels":                     rl.ClassNormal, // listContactChannels
	"POST /organizations/{orgId}/notifications/channels":                    rl.ClassNormal, // createContactChannel
	"DELETE /organizations/{orgId}/notifications/channels/{channelId}":      rl.ClassNormal, // removeContactChannel
	"POST /organizations/{orgId}/notifications/channels/{channelId}/verify": rl.ClassNormal, // verifyContactChannel
	"GET /organizations/{orgId}/notifications/log":                          rl.ClassNormal, // listNotificationDeliveries
	"GET /organizations/{orgId}/notifications/preferences":                  rl.ClassNormal, // getNotificationPreferences
	"PUT /organizations/{orgId}/notifications/preferences":                  rl.ClassNormal, // updateNotificationPreferences
	"GET /organizations/{orgId}/notifications/push-config":                  rl.ClassNormal, // getPushConfig
	"GET /organizations/{orgId}/notifications/push-policy":                  rl.ClassNormal, // getPushPolicy
	"PUT /organizations/{orgId}/notifications/push-policy":                  rl.ClassNormal, // updatePushPolicy
	"GET /organizations/{orgId}/rules":                                      rl.ClassNormal, // listRules
	"POST /organizations/{orgId}/rules":                                     rl.ClassNormal, // createRule
	"DELETE /organizations/{orgId}/rules/{ruleId}":                          rl.ClassNormal, // deleteRule
	"GET /organizations/{orgId}/rules/{ruleId}":                             rl.ClassNormal, // getRule
	"PATCH /organizations/{orgId}/rules/{ruleId}":                           rl.ClassNormal, // updateRule
	"GET /organizations/{orgId}/sites":                                      rl.ClassNormal, // listSites
	"POST /organizations/{orgId}/sites":                                     rl.ClassNormal, // createSite
	"DELETE /organizations/{orgId}/sites/{siteId}":                          rl.ClassNormal, // deleteSite
	"GET /organizations/{orgId}/sites/{siteId}":                             rl.ClassNormal, // getSite
	"PATCH /organizations/{orgId}/sites/{siteId}":                           rl.ClassNormal, // updateSite
	"GET /organizations/{orgId}/sites/{siteId}/members":                     rl.ClassNormal, // listSiteRoles
	"DELETE /organizations/{orgId}/sites/{siteId}/members/{userId}":         rl.ClassNormal, // revokeSiteRole
	"PUT /organizations/{orgId}/sites/{siteId}/members/{userId}":            rl.ClassNormal, // grantSiteRole
	"GET /organizations/{orgId}/sso":                                        rl.ClassNormal, // getSsoConfig
	"PUT /organizations/{orgId}/sso":                                        rl.ClassNormal, // updateSsoConfig
	"GET /organizations/{orgId}/subscription":                               rl.ClassNormal, // getSubscription
	"PUT /organizations/{orgId}/subscription":                               rl.ClassNormal, // changePlan
	"POST /organizations/{orgId}/subscription/cancel":                       rl.ClassNormal, // cancelSubscription
	"POST /organizations/{orgId}/subscription/checkout":                     rl.ClassNormal, // createSubscription
	"POST /organizations/{orgId}/subscription/resume":                       rl.ClassNormal, // resumeSubscription
	"GET /organizations/{orgId}/telemetry/latest":                           rl.ClassNormal, // getLatestReadings
	"GET /organizations/{orgId}/usage":                                      rl.ClassNormal, // getUsage
	// Вне прослойки — собственный периметр и пределы: точка входа
	// устройств (пределы bootstrap по заводскому сертификату и подсети,
	// R1.1.2; проверка, загрузка и отчёт обновления прошивки — 60 в час на
	// устройство по операционному сертификату, R1.2.1), консоль поддержки
	// (отдельный слушатель, T-71), вебхуки платёжного провайдера (подпись,
	// R3), восстановление доступа — его
	// собственные пределы по адресу и подсети (10 и 30 за 15 минут, R0.5.3)
	// строже общего ведра анонимных путей, и двойной счёт расходовал бы
	// ведро регистрации организации и входа попытками восстановления.
	"POST /auth/password-reset":                         rl.ClassExempt, // requestPasswordReset
	"POST /billing/webhooks/{provider}":                 rl.ClassExempt, // handleBillingWebhook
	"POST /devices/bootstrap":                           rl.ClassExempt, // bootstrapDevice
	"POST /devices/certificate/rotate":                  rl.ClassExempt, // rotateDeviceCertificate
	"GET /devices/firmware/update":                      rl.ClassExempt, // checkFirmwareUpdate
	"GET /devices/firmware/{releaseId}/image":           rl.ClassExempt, // downloadFirmwareImage
	"POST /devices/firmware/report":                     rl.ClassExempt, // reportFirmwareUpdate
	"GET /support/audit-log":                            rl.ClassExempt, // supportListAuditLog
	"GET /support/devices":                              rl.ClassExempt, // supportFindDevice
	"POST /support/devices/{deviceId}/force-rebind":     rl.ClassExempt, // supportForceRebindDevice
	"POST /support/devices/{deviceId}/reset-claim-code": rl.ClassExempt, // supportResetClaimCode
	"GET /support/organizations":                        rl.ClassExempt, // supportListOrganizations
	"POST /support/organizations/{orgId}/block":         rl.ClassExempt, // supportBlockOrganization
	"PUT /support/organizations/{orgId}/limit-override": rl.ClassExempt, // supportSetLimitOverride
	"POST /support/organizations/{orgId}/unblock":       rl.ClassExempt, // supportUnblockOrganization
}

// RateClass — класс операции по шаблону маршрута mux
// («GET /api/v1/organizations/{orgId}/devices»): ratelimit.Classifier.
// Неизвестная операция — дорогая (умолчание в безопасную сторону).
func RateClass(pattern string) rl.Class {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		return rl.ClassExpensive
	}
	if c, ok := rateClasses[method+" "+strings.TrimPrefix(path, BaseURL)]; ok {
		return c
	}
	return rl.ClassExpensive
}
