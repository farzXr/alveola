// Package mqtt — подписчик MQTT внутри процесса (R0–R1): источник
// входного потока конвейера приёма вместо Kafka Connect и telemetry.raw
// (13a-technology-stack.md, раздел 13), и разбор тела публикации
// устройства.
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

	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/telemetry/ingestion/adapter/bus"
	"alveola/internal/telemetry/ingestion/app/pipeline"
)

// DefaultShareGroup — группа общей подписки реплик приложения.
const DefaultShareGroup = "ingestion"

// TelemetryFilter — фильтр телеметрии всех устройств
// (deploy/emqx/acl.conf разрешает сервису ровно его).
const TelemetryFilter = "devices/+/telemetry"

// receiveMaximum — сколько неподтверждённых публикаций QoS 1 брокер
// отправляет подписчику (MQTT 5, Receive Maximum). Столько же вмещает
// буфер источника, поэтому обработчик клиента MQTT никогда не ждёт
// конвейер и не задерживает служебные пакеты соединения.
const receiveMaximum = 64

// Options — параметры источника.
type Options struct {
	// InstanceID — идентификатор экземпляра (app.instance_id): из него
	// выводится идентификатор клиента, если mqtt.client_id пуст.
	InstanceID string
	// ShareGroup — группа общей подписки; пусто — DefaultShareGroup.
	// Тесты задают уникальную группу: на общем брокере подписчик соседнего
	// теста в той же группе забирал бы часть сообщений.
	ShareGroup string
	Clock      clock.Clock
	Logger     *slog.Logger
}

// Source — источник сообщений из общей подписки
// $share/<группа>/devices/+/telemetry слушателя сервисов брокера
// (реализует bus.MessageSource).
//
// Почему общая подписка: на R0.3.9 приложение работает в двух репликах,
// и без $share каждое показание обработали бы обе — с двумя записями в
// хранилище и двумя оценками правил. Общая подписка отдаёт сообщение ровно
// одной реплике, а стратегия брокера hash_clientid
// (deploy/emqx/emqx.conf) — всегда одной и той же для устройства, что
// сохраняет порядок его показаний.
//
// Подтверждение — ручное (EnableManualAcknowledgment): PUBACK уходит
// брокеру только после обработки сообщения конвейером (bus.RawConsumer).
//
// Сессия НЕ сохраняется (Clean Start, Session Expiry = 0), и это
// существенно для общей подписки. Отключённая, но сохранённая сессия
// остаётся участником группы, и брокер продолжает отдавать ей сообщения
// (проверено на 5.8.6: при двух участниках, один из которых отключён,
// он «получил» 8 из 20 сообщений). Реплика в Kubernetes после
// перезапуска получает новое имя пода и новый идентификатор клиента —
// такая сессия не была бы продолжена никогда, и показания терялись бы до
// истечения её срока. Несохраняемая сессия при разрыве выходит из группы,
// а её неподтверждённые сообщения брокер переотправляет другим
// участникам (проверено: 20 из 20). Остаточный риск — перезапуск
// единственной реплики теряет до receiveMaximum сообщений в обработке;
// на R0.3.9 реплик две.
type Source struct {
	cfg        autopaho.ClientConfig
	filter     string
	clock      clock.Clock
	logger     *slog.Logger
	deliveries chan bus.Delivery

	mu sync.Mutex
	cm *autopaho.ConnectionManager
}

var _ bus.MessageSource = (*Source)(nil)

// NewSource готовит источник по разделу mqtt конфигурации.
func NewSource(cfg config.MQTT, opts Options) (*Source, error) {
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
	clientID := cfg.ClientID
	if clientID == "" {
		clientID = "alveola-ingestion-" + opts.InstanceID
	}
	s := &Source{
		filter:     "$share/" + opts.ShareGroup + "/" + TelemetryFilter,
		clock:      opts.Clock,
		logger:     opts.Logger,
		deliveries: make(chan bus.Delivery, receiveMaximum),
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
		ConnectPacketBuilder: func(c *paho.Connect, _ *url.URL) (*paho.Connect, error) {
			if c.Properties == nil {
				c.Properties = &paho.ConnectProperties{}
			}
			rm := uint16(receiveMaximum)
			c.Properties.ReceiveMaximum = &rm
			return c, nil
		},
		OnConnectionUp: s.onConnectionUp,
		OnConnectError: func(err error) {
			s.logger.Warn("приём телеметрии: нет подключения к брокеру MQTT", "err", err)
		},
		ClientConfig: paho.ClientConfig{
			ClientID:                   clientID,
			EnableManualAcknowledgment: true,
			OnPublishReceived:          []func(paho.PublishReceived) (bool, error){s.onPublish},
			OnClientError: func(err error) {
				s.logger.Warn("приём телеметрии: ошибка клиента MQTT", "err", err)
			},
		},
	}
	return s, nil
}

// Open запускает подключение. Брокер может быть ещё недоступен: autopaho
// подключается в фоне с отсрочкой, и процесс не падает из-за брокера,
// поднимающегося позже приложения.
func (s *Source) Open(ctx context.Context) error {
	cm, err := autopaho.NewConnection(context.WithoutCancel(ctx), s.cfg)
	if err != nil {
		return fmt.Errorf("mqtt: подключение: %w", err)
	}
	s.mu.Lock()
	s.cm = cm
	s.mu.Unlock()
	return nil
}

// onConnectionUp подписывается заново после каждого подключения: при
// новой сессии брокер подписок не помнит. Вызов autopaho не должен
// блокироваться, поэтому подписка — в отдельной горутине.
func (s *Source) onConnectionUp(cm *autopaho.ConnectionManager, _ *paho.Connack) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ack, err := cm.Subscribe(ctx, &paho.Subscribe{
			Subscriptions: []paho.SubscribeOptions{{Topic: s.filter, QoS: 1}},
		})
		switch {
		case err != nil:
			s.logger.Error("приём телеметрии: подписка не оформлена", "filter", s.filter, "err", err)
		case len(ack.Reasons) != 1 || ack.Reasons[0] != 1:
			s.logger.Error("приём телеметрии: брокер отклонил подписку", "filter", s.filter, "reasons", ack.Reasons)
		default:
			s.logger.Info("приём телеметрии: подписка оформлена", "filter", s.filter)
		}
	}()
}

// onPublish передаёт публикацию источнику. Буфер вмещает receiveMaximum
// сообщений, больше брокер без подтверждений не пришлёт — запись в канал
// не блокирует клиента.
func (s *Source) onPublish(pr paho.PublishReceived) (bool, error) {
	pkt, client := pr.Packet, pr.Client
	s.deliveries <- bus.Delivery{
		Message: pipeline.RawMessage{
			Key:        []byte(DeviceFromTopic(pkt.Topic)),
			Value:      pkt.Payload,
			Headers:    map[string]string{HeaderTopic: pkt.Topic},
			ReceivedAt: s.clock.Now(),
		},
		Ack: func() error { return client.Ack(pkt) },
	}
	return true, nil
}

// Poll возвращает очередное сообщение.
func (s *Source) Poll(ctx context.Context) ([]bus.Delivery, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case d := <-s.deliveries:
		return []bus.Delivery{d}, nil
	}
}

// Close отключается от брокера. Сессия не сохраняется: неподтверждённые
// сообщения брокер переотправит другому участнику общей подписки.
func (s *Source) Close(ctx context.Context) error {
	s.mu.Lock()
	cm := s.cm
	s.mu.Unlock()
	if cm == nil {
		return nil
	}
	if err := cm.Disconnect(ctx); err != nil && !errors.Is(err, autopaho.ConnectionDownError) {
		return fmt.Errorf("mqtt: отключение: %w", err)
	}
	return nil
}
