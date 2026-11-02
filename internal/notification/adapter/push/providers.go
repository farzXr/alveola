package push

import (
	"errors"

	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/notification/port"
	"alveola/internal/platform/config"
)

// Providers — подключённые провайдеры push модуля Notifications:
// Web Push (R0.8.6) — канал веб-клиента и PWA; RuStore Push и FCM
// (R2.7.3) — каналы приложения для Android. Выключенный конфигурацией
// провайдер — nil: канал с ним добавить нельзя, оповещения идут
// остальными каналами. Общие у монолита и сервиса notification (R2.5.1).
type Providers struct {
	WebPush *WebPush
	RuStore *RuStore
	FCM     *FCM
}

// NewProviders — провайдеры по разделам webpush, rustore_push и fcm.
// Ключи проверяются здесь, при запуске: пара VAPID, поля ключа
// сервисного аккаунта FCM.
func NewProviders(cfg config.Config) (*Providers, error) {
	var p Providers
	wp, err := New(cfg.WebPush, Config{})
	switch {
	case err == nil:
		p.WebPush = wp
	case !errors.Is(err, ErrNotConfigured):
		return nil, err
	}
	rs, err := NewRuStore(cfg.RuStorePush, nil)
	switch {
	case err == nil:
		p.RuStore = rs
	case !errors.Is(err, ErrRuStoreNotConfigured):
		return nil, err
	}
	fcm, err := NewFCM(cfg.FCM, nil)
	switch {
	case err == nil:
		p.FCM = fcm
	case !errors.Is(err, ErrFCMNotConfigured):
		return nil, err
	}
	return &p, nil
}

// senders — подключённые провайдеры как отправители.
func (p *Providers) senders() map[domain.PushProvider]delivery.Sender {
	out := map[domain.PushProvider]delivery.Sender{}
	if p.WebPush != nil {
		out[domain.PushWebPush] = p.WebPush
	}
	if p.RuStore != nil {
		out[domain.PushRuStore] = p.RuStore
	}
	if p.FCM != nil {
		out[domain.PushFCM] = p.FCM
	}
	return out
}

// Dispatcher — отправитель канала push (10d/10); nil — ни одного
// провайдера: канал push выключен.
func (p *Providers) Dispatcher() *Dispatcher {
	s := p.senders()
	if len(s) == 0 {
		return nil
	}
	return NewDispatcher(s)
}

// ChannelProviders — способы доставки канала push для менеджера
// каналов: проверка адреса, маска, код подтверждения.
func (p *Providers) ChannelProviders() map[channels.ProviderKey]channels.Provider {
	out := map[channels.ProviderKey]channels.Provider{}
	key := func(pp domain.PushProvider) channels.ProviderKey {
		return channels.ProviderKey{Channel: domain.ChannelPush, Push: pp}
	}
	if p.WebPush != nil {
		out[key(domain.PushWebPush)] = p.WebPush
	}
	if p.RuStore != nil {
		out[key(domain.PushRuStore)] = p.RuStore
	}
	if p.FCM != nil {
		out[key(domain.PushFCM)] = p.FCM
	}
	return out
}

// List — подключённые провайдеры (getPushConfig.providers).
func (p *Providers) List() []port.PushProvider {
	out := []port.PushProvider{}
	for pp := range p.senders() {
		out = append(out, pp)
	}
	return out
}
