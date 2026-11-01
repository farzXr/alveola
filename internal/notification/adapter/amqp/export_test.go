package amqp

import (
	"time"

	"github.com/google/uuid"

	"alveola/internal/notification/app/delivery"
)

// Для внешнего пакета тестов (amqp_test).
var (
	// ManifestPermissions — права пользователя приложения из манифеста
	// deploy/staging/rabbitmq-topology.yaml.
	ManifestPermissions = manifestPermissions
	// Message — сообщение доставки, как его публикуют исходящая очередь и
	// повтор.
	Message = message
	// SampleArgs — аргументы доставки без журнала.
	SampleArgs = sampleArgs
)

func sampleArgs() delivery.Args {
	return delivery.Args{DeliveryID: uuid.New(), TenantID: uuid.New(), AlertID: uuid.New(),
		Alert: delivery.AlertSnapshot{DeviceID: uuid.New(), Kind: "THRESHOLD_BREACH", Severity: "WARNING",
			Metric: "CO2_PPM", Value: 1500, Threshold: 1000, TriggeredAt: time.Now().UTC().Truncate(time.Millisecond)}}
}
