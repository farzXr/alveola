// Package httpin — входящий HTTP Gateway (C4 L4 10a/01-http-server.puml,
// 10a/10-rest-handlers.puml): реализация строгого интерфейса,
// порождённого oapi-codegen из alveola-api.yaml (api.StrictServerInterface),
// и регистрация его маршрутов на слушателе клиентского API.
package httpin

import (
	"alveola/api"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// Server — обработчики операций клиентского API. Встраивает
// Unimplemented (unimplemented.gen.go): операция, метод которой объявлен
// здесь, обслуживается; остальные отвечают «операции нет»
// (00-conventions.md, раздел 14). Обработчик — тонкий адаптер: сверка
// организации, вызов порта модуля, перевод ответа в типы контракта.
type Server struct {
	Unimplemented
	telemetry aggregationport.TelemetryAggregation
	tenants   tenantport.Tenant
}

var _ api.StrictServerInterface = (*Server)(nil)

// NewServer собирает обработчики над портами модулей.
func NewServer(telemetry aggregationport.TelemetryAggregation, tenants tenantport.Tenant) *Server {
	return &Server{telemetry: telemetry, tenants: tenants}
}
