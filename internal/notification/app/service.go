package app

import (
	"context"

	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/deliverylog"
	"alveola/internal/notification/app/preferences"
	"alveola/internal/notification/port"
)

// Service реализует входящий порт port.Notifications внутри процесса
// (R0–R1; go-module-structure.md, раздел 2.1): методы порта распределены
// по прикладным сервисам, как компоненты на диаграммах 10d (Contact
// Channel Manager — контактные каналы, Delivery Log — журнал доставки,
// Preference & DND Evaluator — предпочтения, R1.6.4), а Service
// направляет вызов нужному. На R2 тот же порт реализует gRPC-клиент.
type Service struct {
	*channels.Manager
	*deliverylog.Service
	prefs *preferences.Service
}

var _ port.Notifications = (*Service)(nil)

// New собирает сервис модуля.
func New(ch *channels.Manager, log *deliverylog.Service, prefs *preferences.Service) *Service {
	return &Service{Manager: ch, Service: log, prefs: prefs}
}

// GetChannelPreferences — port.Notifications (preferences.Service).
func (s *Service) GetChannelPreferences(ctx context.Context, req port.GetChannelPreferencesRequest) (port.GetChannelPreferencesResponse, error) {
	return s.prefs.GetChannelPreferences(ctx, req)
}

// SetChannelPreferences — port.Notifications (preferences.Service).
func (s *Service) SetChannelPreferences(ctx context.Context, req port.SetChannelPreferencesRequest) (port.SetChannelPreferencesResponse, error) {
	return s.prefs.SetChannelPreferences(ctx, req)
}
