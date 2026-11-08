//go:build wireinject

package main

import (
	"context"

	"github.com/google/wire"

	runtimeassembly "alveola/internal/device/runtime/adapter/assembly"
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
		httpx.NewHealth,
		newPool,
		newRedis,
		newClock,
		newDevices,
		newCipher,
		newDeadLetters,
		newBus,
		runtimeassembly.Store,
		newCommands,
		runtimeassembly.Port,
		newLoops,
		newWorkers,
		newOps,
		newGRPCServer,
		wire.Struct(new(svc.App), "Logger", "Health", "Ops", "GRPC", "Workers"),
	)
	return nil, nil, nil // тело заменяется генератором
}
