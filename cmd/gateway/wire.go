//go:build wireinject

package main

import (
	"context"

	"github.com/google/wire"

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
		newClock,
		newCipher,
		newDeadLetters,
		newBus,
		newRedis,
		newProblemWriter,
		newAuthenticator,
		newClients,
		newBinder,
		newDecisionCache,
		newAuthorizer,
		newRateLimiter,
		newSessions,
		newConsoleSessions,
		newBucket,
		newExportLinks,
		newSubscriptions,
		newListeners,
		newWorkers,
		newGRPCServer,
		svc.NewOps,
		wire.Struct(new(svc.App), "Logger", "Health", "Ops", "GRPC", "Workers", "Listeners"),
	)
	return nil, nil, nil // тело заменяется генератором
}
