//go:build wireinject

package main

import (
	"context"

	"github.com/google/wire"

	identityassembly "alveola/internal/device/identity/adapter/assembly"
	"alveola/internal/platform/config"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/svc"
)

// InitializeApp собирает сервис. Файл участвует только в генерации (тег
// wireinject); в сборке — порождённый wire_gen.go. Перепорождение:
// make gen-wire.
func InitializeApp(ctx context.Context, cfg config.Config) (*svc.App, func(), error) {
	wire.Build(
		newTelemetry,
		newLogger,
		newProblemWriter,
		httpx.NewHealth,
		newPool,
		newRedis,
		newClock,
		newTenants,
		newCipher,
		newDeadLetters,
		newBus,
		newLimiter,
		newBinding,
		newProvisioning,
		newDevices,
		identityassembly.Bound,
		newSubscriptions,
		newBrokerHook,
		newDeviceServer,
		newWorkers,
		newOps,
		newGRPCServer,
		wire.Struct(new(svc.App), "Logger", "Health", "Ops", "GRPC", "Workers"),
	)
	return nil, nil, nil // тело заменяется генератором
}
