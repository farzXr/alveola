package mqtt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"

	"alveola/internal/device/runtime/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
)

// AckFilter — фильтр подтверждений команд всех устройств (FR-19a;
// deploy/emqx/acl.conf разрешает сервису ровно его).
const AckFilter = "devices/+/commands/ack"

// AckHandler — обработка подтверждения (commands.Service).
type AckHandler interface {
	OnAck(ctx context.Context, device uuid.UUID, ack domain.CommandAck) error
}

type ack struct {
	device uuid.UUID
	ack    domain.CommandAck
}

// AckSubscriber — подписчик подтверждений команд (R1.2.3): общая подписка
// $share/runtime/devices/+/commands/ack слушателя сервисов. QoS 1:
// подтверждение — единственный путь к состоянию «применена», и его потеря
// оставила бы команду «переданной» до истечения; повтор безвреден (вторая
// обработка ничего не меняет). Идентификатор клиента — отдельный от
// подписчика признаков живости: брокер разрывает прежнее подключение с
// тем же идентификатором.
type AckSubscriber struct {
	cfg     autopaho.ClientConfig
	filter  string
	handler AckHandler
	logger  *slog.Logger
	queue   chan ack

	mu sync.Mutex
	cm *autopaho.ConnectionManager
}

// NewAcks готовит подписчика подтверждений по разделу mqtt конфигурации.
func NewAcks(cfg config.MQTT, h AckHandler, opts Options) (*AckSubscriber, error) {
	server, err := url.Parse(cfg.BrokerURL)
	if err != nil || (server.Scheme != "mqtt" && server.Scheme != "tls") {
		return nil, errors.New("mqtt.broker_url: ожидается адрес mqtt://host:port или tls://host:port")
	}
	if opts.ShareGroup == "" {
		opts.ShareGroup = DefaultShareGroup
	}
	if opts.Clock == nil {
		opts.Clock = clock.System{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	clientID := "alveola-acks-" + opts.InstanceID
	if cfg.ClientID != "" {
		clientID = cfg.ClientID + "-acks"
	}
	s := &AckSubscriber{
		filter:  "$share/" + opts.ShareGroup + "/" + AckFilter,
		handler: h,
		logger:  opts.Logger,
		queue:   make(chan ack, buffer),
	}
	s.cfg = autopaho.ClientConfig{
		ServerUrls:                    []*url.URL{server},
		KeepAlive:                     30,
		CleanStartOnInitialConnection: true,
		SessionExpiryInterval:         0,
		ReconnectBackoff:              autopaho.NewExponentialBackoff(time.Second, 30*time.Second, time.Second, 2),
		ConnectTimeout:                10 * time.Second,
		ConnectUsername:               cfg.Username,
		ConnectPassword:               []byte(cfg.Password.Reveal()),
		OnConnectionUp:                s.onConnectionUp,
		OnConnectError: func(err error) {
			s.logger.Warn("подтверждения команд: нет подключения к брокеру MQTT", "err", err)
		},
		ClientConfig: paho.ClientConfig{
			ClientID:          clientID,
			OnPublishReceived: []func(paho.PublishReceived) (bool, error){s.onPublish},
			OnClientError: func(err error) {
				s.logger.Warn("подтверждения команд: ошибка клиента MQTT", "err", err)
			},
		},
	}
	return s, nil
}

// Run подключается к брокеру и обрабатывает подтверждения до отмены ctx.
func (s *AckSubscriber) Run(ctx context.Context) error {
	cm, err := autopaho.NewConnection(context.WithoutCancel(ctx), s.cfg)
	if err != nil {
		return fmt.Errorf("mqtt: подключение: %w", err)
	}
	s.mu.Lock()
	s.cm = cm
	s.mu.Unlock()
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := cm.Disconnect(cctx); err != nil && !errors.Is(err, autopaho.ConnectionDownError) {
			s.logger.WarnContext(cctx, "подтверждения команд: отключение от брокера", "err", err)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case a := <-s.queue:
			if err := s.handler.OnAck(ctx, a.device, a.ack); err != nil && ctx.Err() == nil {
				s.logger.WarnContext(ctx, "подтверждения команд: подтверждение не учтено", "device_id", a.device,
					"command_id", a.ack.CommandID, "err", err)
			}
		}
	}
}

func (s *AckSubscriber) onConnectionUp(cm *autopaho.ConnectionManager, _ *paho.Connack) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		sub, err := cm.Subscribe(ctx, &paho.Subscribe{
			Subscriptions: []paho.SubscribeOptions{{Topic: s.filter, QoS: 1}},
		})
		switch {
		case err != nil:
			s.logger.Error("подтверждения команд: подписка не оформлена", "filter", s.filter, "err", err)
		case len(sub.Reasons) != 1 || sub.Reasons[0] > 1:
			s.logger.Error("подтверждения команд: брокер отклонил подписку", "filter", s.filter, "reasons", sub.Reasons)
		default:
			s.logger.Info("подтверждения команд: подписка оформлена", "filter", s.filter)
		}
	}()
}

func (s *AckSubscriber) onPublish(pr paho.PublishReceived) (bool, error) {
	device, a, err := domain.ParseAck(pr.Packet.Topic, pr.Packet.Payload)
	if err != nil {
		s.logger.Warn("подтверждения команд: сообщение отброшено", "topic", pr.Packet.Topic, "err", err)
		return true, nil
	}
	select {
	case s.queue <- ack{device: device, ack: a}:
	default:
		s.logger.Warn("подтверждения команд: очередь переполнена", "device_id", device)
	}
	return true, nil
}
