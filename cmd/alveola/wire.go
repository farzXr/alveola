//go:build wireinject

package main

import (
	"context"

	"github.com/google/wire"

	"alveola/internal/platform/config"
	"alveola/internal/platform/httpx"
)

// InitializeApp собирает приложение. Файл участвует только в генерации
// (тег wireinject); в сборке — порождённый wire_gen.go. Перепорождение:
// make gen-wire.
//
// Задачи, добавляющие компоненты (пул PostgreSQL, модули домена),
// дописывают провайдеры в wire.Build и поля в App.
func InitializeApp(ctx context.Context, cfg config.Config) (*App, func(), error) {
	wire.Build(
		newTelemetry,
		newLogger,
		newProblemWriter,
		httpx.NewHealth,
		newPool,
		newClock,
		newCipher,
		newDeadLetters,
		newBus,
		newClickHouse,
		newDevicesClient,
		newDeviceRegistry,
		newBoundDevices,
		newResolutionCache,
		newIngestionCache,
		newIngestionValidator,
		newBrokerAuthz,
		newIngestion,
		newMonitoringJobs,
		newAlertLifecycle,
		newMonitoring,
		newEmail,
		newNotificationJobs,
		newNotificationAssembly,
		newNotifications,
		newNotificationSystem,
		newKeyVault,
		newTenantKeys,
		newPushProviders,
		newContactChannels,
		newNotificationPreferences,
		newNotificationPort,
		newNotificationMembers,
		newAuthenticator,
		newRedis,
		newTenantModule,
		newTenantJobs,
		newDeviceTenantStatus,
		newSchedulerRetention,
		newSchedulerSources,
		newKeyDestruction,
		newSchedulerJobs,
		newExportBucket,
		newExportLinks,
		newTenants,
		newDecisionCache,
		newAuthorizer,
		newKeycloakAdmin,
		newRecovery,
		newFlags,
		newIdentity,
		newIdentityMembers,
		newSessions,
		newConsoleSessions,
		newAdmin,
		newPlatformHealth,
		newActivityLog,
		newActivityLogPort,
		newAdminActivity,
		newGatewayMembers,
		newGatewayBindings,
		newGatewayTenantStatus,
		newBinder,
		newRateLimiter,
		newRuntimeStore,
		newRuntimeCommands,
		newDeviceRuntime,
		newDeviceRuntimePort,
		newDeviceCommands,
		newDeviceBinding,
		newDevices,
		newMonitoringClient,
		newMonitoringRules,
		newTenantRuleUsage,
		newTenantDeviceUsage,
		newRuleRegistry,
		newTelemetryAggregation,
		newPublicServer,
		newSupportServer,
		newProvisioning,
		newDeviceServer,
		newCertificateRevoker,
		newGRPCServer,
		newOpsServer,
		wire.Struct(new(App), "*"),
	)
	return nil, nil, nil // тело заменяется генератором
}
