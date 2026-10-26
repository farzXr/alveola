package bus

import (
	"context"

	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

// TenantStatusConsumer — имя потребителя tenant.status.changed Gateway.
const TenantStatusConsumer = "gateway.tenant-status"

// TenantContexts — процессный кэш состояния организаций контекста
// запроса (*tenantctx.Binder).
type TenantContexts interface {
	Invalidate(tenantID uuid.UUID)
}

// TenantStatus — подписчик tenant.status.changed: сброс процессного кэша
// состояния организации на каждой реплике (EN-R2.2b, R2.2.2). Кэш
// контекста организации живёт в памяти реплики (tenantctx.DefaultTTL):
// приостановка или блокировка организации, сброшенная только на одной
// реплике, на остальных действовала бы до истечения срока записи.
// Подписка широковещательная (msgbus.Subscription.Broadcast): событие
// обрабатывает каждая реплика, а не одна на группу.
type TenantStatus struct {
	contexts TenantContexts
}

// NewTenantStatus возвращает подписчика.
func NewTenantStatus(contexts TenantContexts) *TenantStatus {
	return &TenantStatus{contexts: contexts}
}

// Subscription — подписка для регистрации в шине до её запуска.
func (s *TenantStatus) Subscription() msgbus.Subscription {
	return msgbus.Subscription{
		Topic:     tenantport.TopicTenantStatusChanged,
		Consumer:  TenantStatusConsumer,
		Handler:   s.Handle,
		Broadcast: true,
	}
}

// Handle сбрасывает запись организации: следующий запрос прочитает
// состояние из Tenant Management. Лишний сброс стоит одного обращения,
// пропущенный — окна, в котором заблокированная организация работает.
func (s *TenantStatus) Handle(_ context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[tenantport.TenantStatusChanged](e)
	if err != nil {
		return err
	}
	s.contexts.Invalidate(ev.TenantID)
	if e.TenantID != uuid.Nil && e.TenantID != ev.TenantID {
		s.contexts.Invalidate(e.TenantID)
	}
	return nil
}
