package app

import (
	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/deliverylog"
	"alveola/internal/notification/port"
)

// Service реализует входящий порт port.Notifications внутри процесса
// (R0–R1; go-module-structure.md, раздел 2.1): методы порта распределены
// по прикладным сервисам, как компоненты на диаграммах 10d (Contact
// Channel Manager — контактные каналы, Delivery Log — журнал доставки),
// а Service направляет вызов нужному. На R2 тот же порт реализует gRPC-клиент.
type Service struct {
	*channels.Manager
	*deliverylog.Service
}

var _ port.Notifications = (*Service)(nil)

// New собирает сервис модуля.
func New(ch *channels.Manager, log *deliverylog.Service) *Service {
	return &Service{Manager: ch, Service: log}
}
