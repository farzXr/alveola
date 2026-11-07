// Package assembly — сборка модуля Telemetry Aggregation, общая у монолита
// и сервиса telemetry-aggregation (R2.5.3): чтение ClickHouse, текущие
// показания, история и шаги жизненного цикла данных. Зависимости от других
// модулей — их порты в процессе либо gRPC-клиенты.
package assembly

import (
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"alveola/internal/platform/clock"
	"alveola/internal/telemetry/aggregation/adapter/chquery"
	aggregationapp "alveola/internal/telemetry/aggregation/app"
	"alveola/internal/telemetry/aggregation/app/history"
	"alveola/internal/telemetry/aggregation/app/latest"
	"alveola/internal/telemetry/aggregation/app/lifecycle"
	"alveola/internal/telemetry/aggregation/port"
)

// New — порт модуля: текущие показания из ClickHouse (R0.3.7; перечень и
// интервалы устройств — из реестра, открытые тревоги — из Monitoring &
// Rules, R0.6.7), история (R0.6.6; срок хранения тарифа — из Tenant
// Management), смена срока хранения, выгрузка и удаление (R0.6.5, R1.5.2,
// R1.5.3).
func New(conn driver.Conn, plans history.Plans, devices latest.Devices, alerts latest.Alerts,
	clk clock.Clock) port.TelemetryAggregation {
	reader := chquery.New(conn)
	return aggregationapp.New(latest.New(reader, devices, alerts, clk), history.New(reader, plans, clk),
		lifecycle.New(reader, reader))
}
