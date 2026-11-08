// Package bus — подписки модуля Tenant Management на события шины: проекция
// правил по rules.changed (R2.5.4) и устройств по device.binding.changed
// (R2.5.5).
package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/platform/msgbus"
	"alveola/internal/tenant/app/ruleusage"
)

// RulesConsumer — имя потребителя rules.changed (журнал доставки, группа
// Kafka, очередь неразобранных rules.changed.dlq.v1).
const RulesConsumer = "tenant.rule-usage"

// Projection — проекция правил (ruleusage.Projection).
type Projection interface {
	Apply(ctx context.Context, tenantID uuid.UUID, c ruleusage.Change) error
}

var errEmptyIDs = errors.New("rules.changed без организации или правила")

func errUnknownChange(kind string) error {
	return fmt.Errorf("rules.changed: неизвестный вид изменения %q", kind)
}

// Rules — подписчик rules.changed.
type Rules struct {
	projection Projection
}

// NewRules возвращает подписчика.
func NewRules(p Projection) *Rules { return &Rules{projection: p} }

// Subscription — подписка для регистрации в шине до её запуска.
func (r *Rules) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: monitoringport.TopicRulesChanged, Consumer: RulesConsumer, Handler: r.Handle}
}

// Handle применяет событие. Неизвестный вид изменения — дефект сообщения:
// молча пропущенное удаление завысило бы занятое навсегда.
func (r *Rules) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[monitoringport.RulesChanged](e)
	if err != nil {
		return err
	}
	if ev.TenantID == uuid.Nil || ev.RuleID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errEmptyIDs)
	}
	c := ruleusage.Change{RuleID: ev.RuleID, ChangedAt: ev.ChangedAt.Time}
	if ev.DeviceID != nil {
		c.DeviceID = *ev.DeviceID
	}
	switch ev.Change {
	case monitoringport.RuleCreated, monitoringport.RuleUpdated:
	case monitoringport.RuleDeleted:
		c.Deleted = true
	default:
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errUnknownChange(ev.Change))
	}
	return r.projection.Apply(ctx, ev.TenantID, c)
}
