package push

import (
	"context"
	"fmt"

	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
)

// Dispatcher — отправитель канала push (10d/10, Dispatcher; R2.7.3):
// реализует delivery.Sender и передаёт задание адаптеру провайдера
// канала записи (delivery.Task.PushProvider). Выбор канала и
// переключение на резервный — не здесь: их делают отбор адресатов и
// доставка (domain/push, 10d/05), диспетчер только маршрутизирует.
// Добавление провайдера — одна реализация delivery.Sender и строка в
// перечне диспетчера (10d/10: контракт Notifications не меняется).
type Dispatcher struct {
	byProvider map[domain.PushProvider]delivery.Sender
}

var _ delivery.Sender = (*Dispatcher)(nil)

// NewDispatcher — диспетчер подключённых провайдеров; nil-отправители
// пропускаются (провайдер выключен конфигурацией).
func NewDispatcher(providers map[domain.PushProvider]delivery.Sender) *Dispatcher {
	m := make(map[domain.PushProvider]delivery.Sender, len(providers))
	for p, s := range providers {
		if s != nil {
			m[p] = s
		}
	}
	return &Dispatcher{byProvider: m}
}

// Providers — подключённые провайдеры.
func (d *Dispatcher) Providers() []domain.PushProvider {
	out := make([]domain.PushProvider, 0, len(d.byProvider))
	for p := range d.byProvider {
		out = append(out, p)
	}
	return out
}

// Send — delivery.Sender. Задание без провайдера — канал Web Push (записи
// до R2.7.3 и каналы R0.8.6 провайдера не несли бы, но канал push без
// провайдера запрещён схемой — это только защита). Провайдер выключен
// конфигурацией после подтверждения канала — окончательный отказ: повтор
// не поможет, а доставка переключится на резервный канал.
func (d *Dispatcher) Send(ctx context.Context, t delivery.Task) (delivery.Receipt, error) {
	p := t.PushProvider
	if p == "" {
		p = domain.PushWebPush
	}
	s, ok := d.byProvider[p]
	if !ok {
		return delivery.Receipt{}, &delivery.SendError{Reason: "провайдер push не подключён", Permanent: true,
			Err: fmt.Errorf("провайдер %s", p)}
	}
	return s.Send(ctx, t)
}
