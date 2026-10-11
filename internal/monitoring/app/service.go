package app

import (
	"context"
	"errors"

	"alveola/internal/monitoring/app/alertquery"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/app/rules"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
)

// Service реализует входящий порт port.MonitoringRules внутри процесса
// (R0–R1; go-module-structure.md, раздел 2.1): методы порта
// распределены по прикладным сервисам, как компоненты на диаграммах
// 10c (Rule Manager — правила, Alert Repository — чтение тревог, Alert
// Lifecycle Manager — подтверждение), а Service направляет вызов
// нужному. На R2 тот же порт реализует gRPC-клиент.
type Service struct {
	*rules.Manager
	*alertquery.Service
	lifecycle *alerts.Service
}

var _ port.MonitoringRules = (*Service)(nil)

// New собирает сервис модуля. lifecycle — nil у экземпляра, который
// только читает и считает (отчёт об использовании модуля tenant):
// подтверждение и ручное закрытие у него — apperr.Unavailable.
func New(r *rules.Manager, query *alertquery.Service, lifecycle *alerts.Service) *Service {
	return &Service{Manager: r, Service: query, lifecycle: lifecycle}
}

var errNoLifecycle = errors.New("monitoring: экземпляр без жизненного цикла тревог не подтверждает и не закрывает тревоги")

// AcknowledgeAlert — port.MonitoringRules (alerts.Service.AcknowledgeAlert).
func (s *Service) AcknowledgeAlert(ctx context.Context, req port.AcknowledgeAlertRequest) (port.AcknowledgeAlertResponse, error) {
	if s.lifecycle == nil {
		return port.AcknowledgeAlertResponse{}, apperr.Wrap(apperr.Unavailable, errNoLifecycle)
	}
	return s.lifecycle.AcknowledgeAlert(ctx, req)
}

// ResolveAlert — port.MonitoringRules (alerts.Service.ResolveAlert).
func (s *Service) ResolveAlert(ctx context.Context, req port.ResolveAlertRequest) (port.ResolveAlertResponse, error) {
	if s.lifecycle == nil {
		return port.ResolveAlertResponse{}, apperr.Wrap(apperr.Unavailable, errNoLifecycle)
	}
	return s.lifecycle.ResolveAlert(ctx, req)
}
