// Package grpcin — входящий адаптер gRPC модуля Monitoring & Rules. Сервер
// alveola.monitoringrules.v1.MonitoringRulesService целиком вводит задача
// выделения R2.5.4; с R2.5.3 он отдаёт перечень тревог сервису агрегации
// (server.go). Здесь — разбор запроса создания правила, чьё значение решено
// в шаблоне выделения (R2.5.1, сверка R0.10.6 G5-07).
package grpcin

import (
	monitoringrulesv1 "alveola/gen/alveola/monitoringrules/v1"
	"alveola/internal/monitoring/port"
)

// NoiseSettings — параметры подавления шума запроса создания правила:
// указатель nil означает «умолчание», ноль — законное значение
// (port.CreateRuleRequest).
func NoiseSettings(req *monitoringrulesv1.CreateRuleRequest, into *port.CreateRuleRequest) {
	into.HysteresisValue = req.HysteresisOverride
	into.ForDurationSec = req.ForDurationOverrideSec
	into.RepeatIntervalSec = req.RepeatIntervalOverrideSec
	// Прежние поля 6–8 без присутствия: 0 у старого клиента значил «не
	// задано» (контракт, CreateRuleRequest).
	//nolint:staticcheck // чтение устаревших полей — назначение этой функции
	if into.HysteresisValue == nil && req.HysteresisValue != 0 {
		v := req.HysteresisValue //nolint:staticcheck // то же
		into.HysteresisValue = &v
	}
	//nolint:staticcheck // то же
	if into.ForDurationSec == nil && req.ForDurationSec != 0 {
		v := req.ForDurationSec //nolint:staticcheck // то же
		into.ForDurationSec = &v
	}
	//nolint:staticcheck // то же
	if into.RepeatIntervalSec == nil && req.RepeatIntervalSec != 0 {
		v := req.RepeatIntervalSec //nolint:staticcheck // то же
		into.RepeatIntervalSec = &v
	}
}
