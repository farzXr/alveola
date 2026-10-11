package app

import (
	"context"

	"alveola/internal/device/identity/app/validate"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/pg"
)

// Service реализует входящий порт port.DeviceRegistry внутри процесса
// (R0–R1; go-module-structure.md, раздел 2.1) и направляет вызов
// прикладному сервису, как компоненты на диаграммах 10f. На R2 тот же
// порт реализует gRPC-клиент.
type Service struct {
	validate *validate.Service
}

// New собирает сервис модуля.
func New(pool *pg.Pool, repo validate.Repository) *Service {
	return &Service{validate: validate.New(pool, repo)}
}

// ResolveDevice — port.DeviceRegistry.
func (s *Service) ResolveDevice(ctx context.Context, req port.ResolveDeviceRequest) (port.ResolveDeviceResponse, error) {
	return s.validate.ResolveDevice(ctx, req)
}

// Проверка на этапе компиляции.
var _ port.DeviceRegistry = (*Service)(nil)
