// Package mqtt — подписчик признаков живости устройств внутри процесса
// (R0–R1): общая подписка $share/runtime/devices/+/heartbeat слушателя
// сервисов брокера вместо потока device.heartbeat через Kafka Connect
// (06-data-contracts.md, раздел 3.3a; 13a-technology-stack.md, раздел 13),
// как подписчик телеметрии конвейера приёма (R0.3.4).
package mqtt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
)

// DefaultShareGroup — группа общей подписки реплик приложения.
const DefaultShareGroup = "runtime"

// HeartbeatFilter — фильтр признаков живости всех устройств
// (deploy/emqx/acl.conf разрешает сервису ровно его).
const HeartbeatFilter = "devices/+/heartbeat"

// buffer — признаков в очереди обработки. Переполнение — признак
// отбрасывается с записью в журнал: следующий придёт через 30 с, а порог
// (85 с) переживает два пропущенных подряд.
const buffer = 256

// Handler — обработка признака живости (liveness.Tracker).
type Handler interface {
	OnHeartbeat(ctx context.Context, id uuid.UUID, receivedAt time.Time) error
}

// Options — параметры подписчика.
type Options struct {
	// InstanceID — идентификатор экземпляра (app.instance_id).
	InstanceID string
	// ShareGroup — группа общей подписки; пусто — DefaultShareGroup.
	ShareGroup string
	Clock      clock.Clock
	Logger     *slog.Logger
}

// heartbeat — момент приёма признака устройства.
type heartbeat struct {
	device     uuid.UUID
	receivedAt time.Time
}

// Subscriber — подписчик признаков живости.
//
// QoS 0 и без ручного подтверждения: потеря отдельного признака по
// построению безвредна (порог — три периода), а повторная доставка
// старого признака после переподключения задержанным временем приёма
// продлила бы срок молчащего устройства. Сессия не сохраняется — как у
// подписчика телеметрии (R0.3.4): отключённая сохранённая сессия
// оставалась бы участником общей подписки.
type Subscriber struct {
	cfg     autopaho.ClientConfig
	filter  string
	handler Handler
	clock   clock.Clock
	logger  *slog.Logger
	queue   chan heartbeat

	mu sync.Mutex
	cm *autopaho.ConnectionManager
}

// New готовит подписчика по разделу mqtt конфигурации. Идентификатор
// клиента — mqtt.client_id с суффиксом «-runtime» либо
// «alveola-runtime-<app.instance_id>»: брокер разрывает прежнее
// подключение с тем же идентификатором, а подписчик телеметрии того же
// процесса подключён со своим.
func New(cfg config.MQTT, h Handler, opts Options) (*Subscriber, error) {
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
	clientID := "alveola-runtime-" + opts.InstanceID
	if cfg.ClientID != "" {
		clientID = cfg.ClientID + "-runtime"
	}
	s := &Subscriber{
		filter:  "$share/" + opts.ShareGroup + "/" + HeartbeatFilter,
		handler: h,
		clock:   opts.Clock,
		logger:  opts.Logger,
		queue:   make(chan heartbeat, buffer),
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
			s.logger.Warn("признаки живости: нет подключения к брокеру MQTT", "err", err)
		},
		ClientConfig: paho.ClientConfig{
			ClientID:          clientID,
			OnPublishReceived: []func(paho.PublishReceived) (bool, error){s.onPublish},
			OnClientError: func(err error) {
				s.logger.Warn("признаки живости: ошибка клиента MQTT", "err", err)
			},
		},
	}
	return s, nil
}

// Run подключается к брокеру и обрабатывает признаки до отмены ctx.
// Брокер может быть ещё недоступен: autopaho подключается в фоне.
func (s *Subscriber) Run(ctx context.Context) error {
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
			s.logger.WarnContext(cctx, "признаки живости: отключение от брокера", "err", err)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case hb := <-s.queue:
			if err := s.handler.OnHeartbeat(ctx, hb.device, hb.receivedAt); err != nil && ctx.Err() == nil {
				// Временный отказ (Redis, база) не повторяется: следующий
				// признак придёт через 30 с.
				s.logger.WarnContext(ctx, "признаки живости: признак не учтён", "device_id", hb.device, "err", err)
			}
		}
	}
}

// onConnectionUp подписывается заново после каждого подключения.
func (s *Subscriber) onConnectionUp(cm *autopaho.ConnectionManager, _ *paho.Connack) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ack, err := cm.Subscribe(ctx, &paho.Subscribe{
			Subscriptions: []paho.SubscribeOptions{{Topic: s.filter, QoS: 0}},
		})
		switch {
		case err != nil:
			s.logger.Error("признаки живости: подписка не оформлена", "filter", s.filter, "err", err)
		case len(ack.Reasons) != 1 || ack.Reasons[0] != 0:
			s.logger.Error("признаки живости: брокер отклонил подписку", "filter", s.filter, "reasons", ack.Reasons)
		default:
			s.logger.Info("признаки живости: подписка оформлена", "filter", s.filter)
		}
	}()
}

// onPublish ставит признак в очередь; время приёма — сейчас: опорное
// время признака — приём платформой, а не часы устройства
// (06-data-contracts.md, раздел 3.3a, received_at).
func (s *Subscriber) onPublish(pr paho.PublishReceived) (bool, error) {
	at := s.clock.Now()
	id, err := Parse(pr.Packet.Topic, pr.Packet.Payload)
	if err != nil {
		s.logger.Debug("признаки живости: сообщение отброшено", "topic", pr.Packet.Topic, "err", err)
		return true, nil
	}
	select {
	case s.queue <- heartbeat{device: id, receivedAt: at}:
	default:
		s.logger.Warn("признаки живости: очередь переполнена, признак отброшен", "device_id", id)
	}
	return true, nil
}

// body — тело признака живости devices/{id}/heartbeat (DeviceHeartbeat.avsc
// без полей платформы device_id и received_at): {sent_at,
// firmware_version, uptime_sec, rssi_dbm}, все — справочные. Разбирается,
// чтобы отличить признак от мусора: состоянию связи нужен только факт и
// момент приёма.
type body struct {
	SentAt          *int64  `json:"sent_at"`
	FirmwareVersion *string `json:"firmware_version"`
	UptimeSec       *int64  `json:"uptime_sec"`
	RSSIDBm         *int32  `json:"rssi_dbm"`
}

// Parse — устройство признака: идентификатор из топика (его подтвердил
// брокер — ACL пускает устройство только в свой топик) и тело — JSON-объект
// признака.
func Parse(topic string, payload []byte) (uuid.UUID, error) {
	parts := strings.Split(topic, "/")
	if len(parts) != 3 || parts[0] != "devices" || parts[2] != "heartbeat" {
		return uuid.Nil, fmt.Errorf("топик %q — не признак живости", topic)
	}
	id, err := uuid.Parse(parts[1])
	if err != nil {
		return uuid.Nil, errors.New("идентификатор устройства в топике не UUID")
	}
	var b body
	dec := json.NewDecoder(bytes.NewReader(payload))
	if err := dec.Decode(&b); err != nil {
		return uuid.Nil, errors.New("тело не разбирается как JSON-объект признака живости")
	}
	if dec.More() {
		return uuid.Nil, errors.New("после объекта признака есть данные")
	}
	return id, nil
}
