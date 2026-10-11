package bus

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

// DataRequestsConsumer — имя потребителя tenant.data-request.created в шине.
const DataRequestsConsumer = "scheduler.data-requests"

// RequestPlanner — постановка задания заявки (app/datareq.Planner).
type RequestPlanner interface {
	Plan(ctx context.Context, kind tenantport.DataRequestKind, requestID, tenantID uuid.UUID) error
}

// DataRequests — подписчик tenant.data-request.created: Scheduler сам ставит
// задание заявки в свою очередь по событию владельца записи
// (tenant-isolation.md, раздел 5.1). Событие пишется в транзакции заявки,
// поэтому заявки без задания нет; повтор доставки второго задания не
// ставит (уникальность задания по заявке).
type DataRequests struct {
	planner RequestPlanner
}

// NewDataRequests возвращает подписчика.
func NewDataRequests(p RequestPlanner) *DataRequests { return &DataRequests{planner: p} }

// Subscription — подписка для регистрации в шине до её запуска.
func (c *DataRequests) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: tenantport.TopicDataRequestCreated, Consumer: DataRequestsConsumer, Handler: c.Handle}
}

var errBadRequestEvent = errors.New("событие заявки без заявки или с организацией, отличной от заголовка")

// Handle ставит задание заявки. Отказ постановки — временный: шина
// повторит доставку.
func (c *DataRequests) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[tenantport.DataRequestCreated](e)
	if err != nil {
		return err
	}
	if ev.TenantID != e.TenantID || ev.TenantID == uuid.Nil || ev.RequestID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errBadRequestEvent)
	}
	return c.planner.Plan(ctx, ev.Kind, ev.RequestID, ev.TenantID)
}
