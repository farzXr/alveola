package app

import (
	"alveola/internal/device/runtime/app/commands"
	"alveola/internal/device/runtime/app/status"
	"alveola/internal/device/runtime/port"
)

// Псевдонимы — чтобы встроить два типа с одинаковым именем Service.
type (
	statusService   = status.Service
	commandsService = commands.Service
)

// Service — входящий порт port.DeviceRuntime внутри процесса: состояние
// связи (app/status, R0.5.5) и команды устройствам (app/commands, R1.2.3).
// На R2 тот же порт реализует gRPC-клиент сервиса Device Runtime.
type Service struct {
	*statusService
	*commandsService
}

// New объединяет состояние связи и команды.
func New(s *status.Service, c *commands.Service) Service {
	return Service{statusService: s, commandsService: c}
}

var _ port.DeviceRuntime = Service{}
