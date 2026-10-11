package app

import (
	"alveola/internal/monitoring/app/alertquery"
	"alveola/internal/monitoring/app/rules"
	"alveola/internal/monitoring/port"
)

// Service реализует входящий порт port.MonitoringRules внутри процесса
// (R0–R1; go-module-structure.md, раздел 2.1): методы порта
// распределены по прикладным сервисам, как компоненты на диаграммах
// 10c (Rule Manager — правила, Alert Repository — чтение тревог), а
// Service направляет вызов нужному. На R2 тот же порт реализует
// gRPC-клиент.
type Service struct {
	*rules.Manager
	*alertquery.Service
}

var _ port.MonitoringRules = (*Service)(nil)

// New собирает сервис модуля.
func New(r *rules.Manager, alerts *alertquery.Service) *Service {
	return &Service{Manager: r, Service: alerts}
}
