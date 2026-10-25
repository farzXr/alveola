// Package bus — входящие события модуля admin: журнал действий
// организации (R2.7.1).
package bus

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

// Имена потребителей в шине.
const (
	// ActivityConsumer — потребитель activity.recorded: запись в журнал
	// организации.
	ActivityConsumer = "admin.activity"
	// ActivityRetentionConsumer — потребитель tenant.status.changed:
	// пересчёт срока хранения журнала организации при смене тарифа.
	ActivityRetentionConsumer = "admin.activity-retention"
)

// RetentionApplier — приведение срока хранения журнала к тарифу
// (app/activity.Service).
type RetentionApplier interface {
	ApplyRetention(ctx context.Context, tenantID uuid.UUID) error
}

// Activity — подписчик событий журнала действий организации.
type Activity struct {
	log       port.ActivityLog
	retention RetentionApplier
}

// NewActivity возвращает подписчика над журналом (app/activity.Service
// реализует оба интерфейса).
func NewActivity(log port.ActivityLog, retention RetentionApplier) *Activity {
	return &Activity{log: log, retention: retention}
}

// Subscriptions — подписки для регистрации в шине до её запуска.
func (c *Activity) Subscriptions() []msgbus.Subscription {
	return []msgbus.Subscription{
		{Topic: port.TopicActivityRecorded, Consumer: ActivityConsumer, Handler: c.HandleRecorded},
		{Topic: tenantport.TopicTenantStatusChanged, Consumer: ActivityRetentionConsumer, Handler: c.HandleStatusChanged},
	}
}

var errTenantMismatch = errors.New("организация в теле события не совпадает с заголовком tenant_id")

// HandleRecorded записывает действие события e. Тело, нарушающее
// правила записи, — дефект производителя (неразобранное сообщение без
// повторов); отказ хранилища или порта — временный, шина повторит.
func (c *Activity) HandleRecorded(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[port.ActivityRecorded](e)
	if err != nil {
		return err
	}
	if ev.TenantID != e.TenantID || ev.TenantID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	_, err = c.log.RecordActivity(ctx, port.RecordActivityRequest{EventID: e.ID, Entry: ev.Entry(e.ID)})
	if apperr.Is(err, apperr.Invalid) {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, err)
	}
	return err
}

// HandleStatusChanged пересчитывает срок хранения журнала организации
// события (смена статуса несёт тариф).
func (c *Activity) HandleStatusChanged(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[tenantport.TenantStatusChanged](e)
	if err != nil {
		return err
	}
	if ev.TenantID != e.TenantID || ev.TenantID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	return c.retention.ApplyRetention(ctx, ev.TenantID)
}
