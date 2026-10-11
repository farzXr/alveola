package bus

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

// QuotaConsumer — имя потребителя usage.threshold.reached в шине (R1.6.5).
const QuotaConsumer = "notification.quota"

// QuotaWarner — письмо владельцам о достижении порога
// (internal/notification/app/system.Service).
type QuotaWarner interface {
	SendQuotaWarning(ctx context.Context, eventID uuid.UUID, ev tenantport.UsageThresholdReached) error
}

// Quota — подписчик usage.threshold.reached: занятое ресурса достигло
// 80 % предела тарифа — письмо владельцам организации (FR-12;
// 14-pricing-model.md, раздел 4; шаблон QUOTA_WARNING).
type Quota struct {
	warner QuotaWarner
}

// NewQuota возвращает подписчика.
func NewQuota(w QuotaWarner) *Quota { return &Quota{warner: w} }

// Subscription — подписка для регистрации в шине до её запуска.
func (c *Quota) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: tenantport.TopicUsageThresholdReached, Consumer: QuotaConsumer, Handler: c.Handle}
}

// errQuotaEvent — организация тела не совпадает с конвертом либо ресурс
// вне перечня: дефект производителя.
var errQuotaEvent = errors.New("notification: событие порога с чужой организацией или неизвестным ресурсом")

// Handle разбирает событие и отправляет письма. Ключ идемпотентности
// писем — идентификатор события (event_id): повтор доставки того же
// события второго письма не даёт.
func (c *Quota) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[tenantport.UsageThresholdReached](e)
	if err != nil {
		return err
	}
	switch {
	case ev.TenantID == uuid.Nil || ev.TenantID != e.TenantID:
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errQuotaEvent)
	case ev.Resource != tenantport.UsageResourceDevices && ev.Resource != tenantport.UsageResourceRules &&
		ev.Resource != tenantport.UsageResourceUsers:
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errQuotaEvent)
	}
	return c.warner.SendQuotaWarning(ctx, e.ID, ev)
}
