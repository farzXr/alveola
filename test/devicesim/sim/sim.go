// Package sim — симулятор тестового устройства (R0.3.10): публикует
// показания и признак живости по MQTT 5 в слушатель устройств EMQX с
// операционным сертификатом (взаимная аутентификация TLS, R1.1.4) —
// так же, как прошивка ESP32-S3 (firmware/alveola-device, на сертификатах
// с R1.1.7). Сертификат устройство получает первичным выпуском по
// заводскому (Bootstrap, R1.1.3) и ротирует за 14 суток до истечения
// (Rotate, R1.1.6).
//
// Используется вручную (test/devicesim, команда devicesim), в
// интеграционных тестах приложения и в наборах R0.10.2 (E2E в staging) и
// R0.10.3 (нагрузка: много симуляторов в одном процессе).
package sim

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/url"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
)

// Scenario — сценарий значений показаний.
type Scenario string

// Сценарии.
const (
	// ScenarioNormal — помещение в норме: CO₂ около 600 ppm, 22 °C, 45 %.
	ScenarioNormal Scenario = "normal"
	// ScenarioExceed — превышение: CO₂ около 1400 ppm, выше порога
	// жёстко заданного правила 1000 ppm (R0.3.5) — тревога и письмо.
	ScenarioExceed Scenario = "exceed"
)

// HeartbeatPeriod — период признака живости (FR-18a): фиксирован и от
// интервала показаний не зависит.
const HeartbeatPeriod = 30 * time.Second

// DefaultInterval — интервал передачи показаний по умолчанию (FR-18).
const DefaultInterval = 30 * time.Second

// MinInterval, MaxInterval — допустимый интервал передачи показаний
// устройства (FR-18: от 10 до 3600 с), как диапазон ALVEOLA_TELEMETRY_INTERVAL_SEC
// прошивки (Kconfig). Команда devicesim другого не принимает; тесты,
// которым нужен быстрый симулятор, задают Config.Interval напрямую.
const (
	MinInterval = 10 * time.Second
	MaxInterval = time.Hour
)

// Config — параметры симулятора.
type Config struct {
	// BrokerURL — слушатель устройств: mqtts://host:8883.
	BrokerURL string
	// DeviceID — идентификатор устройства: CN операционного сертификата,
	// идентификатор клиента MQTT (брокер берёт его из сертификата).
	DeviceID uuid.UUID
	// TLS — операционный сертификат устройства и доверие к сертификату
	// брокера (корень устройств, имя сервера): Credentials.TLS после
	// Bootstrap либо собранный вызывающим.
	TLS *tls.Config
	// Interval — интервал показаний; 0 — DefaultInterval (FR-18: 10…3600 с;
	// меньшие значения допустимы только в тестах).
	Interval time.Duration
	// HeartbeatInterval — период признака живости; 0 — HeartbeatPeriod.
	HeartbeatInterval time.Duration
	// Scenario — сценарий значений; пусто — ScenarioNormal.
	Scenario Scenario
	// Count — сколько показаний опубликовать до остановки; 0 — без предела
	// (до отмены контекста).
	Count int
	// FirmwareVersion — значение firmware_version в публикациях.
	FirmwareVersion string
	// Seed — зерно генератора значений; 0 — из идентификатора устройства
	// (воспроизводимый ряд для одного устройства).
	Seed uint64
	// BufferSize — показаний в буфере при потере связи (FR-18b, R1.2.4);
	// 0 — DefaultBufferSize, как у прошивки.
	BufferSize int
	// DrainInterval — период досылки показаний из буфера после
	// восстановления связи; 0 — DefaultDrainInterval.
	DrainInterval time.Duration
	// Logger — журнал; nil — slog.Default().
	Logger *slog.Logger
}

// DefaultBufferSize — ёмкость буфера показаний: 2 ч при 30 с (FR-18b),
// как ALVEOLA_BUFFER_CAPACITY прошивки.
const DefaultBufferSize = 240

// DefaultDrainInterval — досылка буфера: одно показание раз в 1,5 с — ниже
// предела частоты слушателя устройств (1 сообщение в секунду) вместе с
// признаком живости и текущими показаниями, как у прошивки.
const DefaultDrainInterval = 1500 * time.Millisecond

// Buffer — кольцо показаний при потере связи (как alveola_buffer_t
// прошивки): при переполнении вытесняется самое старое.
type Buffer struct {
	items   []Telemetry
	size    int
	Dropped int
}

// NewBuffer — буфер на size показаний.
func NewBuffer(size int) *Buffer { return &Buffer{size: size} }

// Push добавляет показание с отметкой «из буфера».
func (b *Buffer) Push(t Telemetry) {
	t.Buffered = true
	if len(b.items) == b.size {
		b.items = b.items[1:]
		b.Dropped++
	}
	b.items = append(b.items, t)
}

// Peek — самое старое показание; false — буфер пуст.
func (b *Buffer) Peek() (Telemetry, bool) {
	if len(b.items) == 0 {
		return Telemetry{}, false
	}
	return b.items[0], true
}

// Pop извлекает самое старое показание (после подтверждения брокером).
func (b *Buffer) Pop() {
	if len(b.items) > 0 {
		b.items = b.items[1:]
	}
}

// Len — показаний в буфере.
func (b *Buffer) Len() int { return len(b.items) }

// Telemetry — тело публикации в devices/{device_id}/telemetry: формат,
// который разбирает конвейер приёма (R0.3.4), тот же, что у прошивки
// (alveola_core, golden_telemetry.json).
type Telemetry struct {
	MeasuredAt      int64   `json:"measured_at"`
	CO2PPM          float64 `json:"co2_ppm"`
	TemperatureC    float64 `json:"temperature_c"`
	HumidityPct     float64 `json:"humidity_pct"`
	FirmwareVersion string  `json:"firmware_version,omitempty"`
	Buffered        bool    `json:"buffered"`
}

// Heartbeat — тело признака живости devices/{device_id}/heartbeat
// (DeviceHeartbeat.avsc без полей платформы device_id и received_at).
type Heartbeat struct {
	SentAt          int64  `json:"sent_at"`
	FirmwareVersion string `json:"firmware_version,omitempty"`
	UptimeSec       int64  `json:"uptime_sec"`
}

// Generator — ряд показаний сценария.
type Generator struct {
	scenario Scenario
	rnd      *rand.Rand
}

// NewGenerator — генератор сценария s с зерном seed.
func NewGenerator(s Scenario, seed uint64) *Generator {
	// Генератор значений показаний, а не секретов: криптостойкость не
	// нужна, нужна воспроизводимость по зерну.
	// #nosec G404 -- значения показаний, а не секрет.
	return &Generator{scenario: s, rnd: rand.New(rand.NewPCG(seed, seed^0x9E3779B97F4A7C15))} //nolint:gosec // G404: не секрет
}

// Next — следующее показание в момент at.
func (g *Generator) Next(at time.Time, firmware string) Telemetry {
	co2 := 600.0
	if g.scenario == ScenarioExceed {
		co2 = 1400.0
	}
	return Telemetry{
		MeasuredAt:      at.UnixMilli(),
		CO2PPM:          round1(co2 + g.jitter(50)),
		TemperatureC:    round1(22 + g.jitter(0.5)),
		HumidityPct:     round1(45 + g.jitter(3)),
		FirmwareVersion: firmware,
	}
}

// jitter — равномерное отклонение в пределах ±d.
func (g *Generator) jitter(d float64) float64 { return (g.rnd.Float64()*2 - 1) * d }

// round1 — один знак после запятой, как у прошивки.
func round1(v float64) float64 { return math.Round(v*10) / 10 }

// ParseScenario проверяет имя сценария.
func ParseScenario(s string) (Scenario, error) {
	switch Scenario(s) {
	case ScenarioNormal, ScenarioExceed:
		return Scenario(s), nil
	default:
		return "", fmt.Errorf("неизвестный сценарий %q: normal или exceed", s)
	}
}

// Stats — итог работы симулятора.
type Stats struct {
	Telemetry  int
	Heartbeats int
	// Commands — применённые и подтверждённые команды (R1.2.3).
	Commands int
	// Interval — интервал показаний на момент остановки (меняет команда).
	Interval time.Duration
	// Buffered — показания, досланные из буфера после потери связи
	// (R1.2.4); Pending — оставшиеся в буфере; Dropped — вытесненные.
	Buffered int
	Pending  int
	Dropped  int
}

// Command — тело команды devices/{device_id}/commands (06-data-contracts.md,
// раздел 3.4a), как его разбирает прошивка (alveola_core,
// golden_command.json).
type Command struct {
	CommandID            string `json:"command_id"`
	Kind                 string `json:"kind"`
	TelemetryIntervalSec int    `json:"telemetry_interval_sec,omitempty"`
	ExpiresAt            int64  `json:"expires_at"`
}

// CommandAck — подтверждение devices/{device_id}/commands/ack.
type CommandAck struct {
	CommandID            string `json:"command_id"`
	Status               string `json:"status"`
	TelemetryIntervalSec int    `json:"telemetry_interval_sec,omitempty"`
	Error                string `json:"error,omitempty"`
}

// ApplyCommand — решение устройства по команде в момент now (как у
// прошивки, alveola_apply_command): смена интервала в 10–3600 с —
// APPLIED с применённым значением; истёкшая (часы синхронизированы),
// неизвестная или с интервалом вне диапазона — FAILED с кодом.
func ApplyCommand(c Command, now time.Time) (CommandAck, time.Duration) {
	ack := CommandAck{CommandID: c.CommandID, Status: "FAILED"}
	switch {
	case c.ExpiresAt > 0 && now.UnixMilli() > c.ExpiresAt:
		ack.Error = "EXPIRED"
	case c.Kind != "SET_TELEMETRY_INTERVAL":
		ack.Error = "UNSUPPORTED_KIND"
	case c.TelemetryIntervalSec < int(MinInterval/time.Second) || c.TelemetryIntervalSec > int(MaxInterval/time.Second):
		ack.Error = "INTERVAL_RANGE"
	default:
		ack.Status, ack.TelemetryIntervalSec = "APPLIED", c.TelemetryIntervalSec
		return ack, time.Duration(c.TelemetryIntervalSec) * time.Second
	}
	return ack, 0
}

// Run подключается к брокеру и публикует показания и признак живости до
// отмены ctx или до публикации Count показаний. Публикация — QoS 1:
// отказ брокера (код причины PUBACK ≥ 0x80 — например, чужой топик) —
// ошибка ErrRejected. Потеря связи — повторное подключение autopaho;
// показания, пришедшиеся на перерыв, копятся в буфере и досылаются с
// отметкой «из буфера» (FR-18b, R1.2.4), признаки живости пропускаются.
func Run(ctx context.Context, cfg Config) (Stats, error) {
	cfg = withDefaults(cfg)
	if cfg.DeviceID == uuid.Nil || cfg.TLS == nil || len(cfg.TLS.Certificates) == 0 {
		return Stats{}, errors.New("sim: нужны device_id и операционный сертификат")
	}
	broker, err := url.Parse(cfg.BrokerURL)
	if err != nil {
		return Stats{}, fmt.Errorf("sim: адрес брокера: %w", err)
	}
	log := cfg.Logger.With("device_id", cfg.DeviceID)
	id := cfg.DeviceID.String()
	commandTopic := "devices/" + id + "/commands"
	// Команды (R1.2.3) приходят в обработчик клиента, а исполняются в
	// цикле публикаций: смена интервала перезапускает таймер показаний.
	commands := make(chan Command, 8)

	cm, err := autopaho.NewConnection(ctx, autopaho.ClientConfig{
		ServerUrls: []*url.URL{broker},
		KeepAlive:  60,
		// Новая сессия при каждом подключении: подписка на команды
		// оформляется заново в OnConnectionUp, недоставленные команды
		// хранит платформа (R1.2.3), а не брокер.
		CleanStartOnInitialConnection: true,
		ReconnectBackoff:              autopaho.NewConstantBackoff(2 * time.Second),
		ConnectTimeout:                10 * time.Second,
		// Пароля нет: устройство аутентифицирует сертификат, идентификатор
		// клиента брокер берёт из его CN (deploy/emqx/emqx.conf).
		TlsCfg: cfg.TLS,
		OnConnectionUp: func(cm *autopaho.ConnectionManager, _ *paho.Connack) {
			log.Info("подключено к брокеру", "broker", broker.Redacted())
			// Подписка — после КАЖДОГО подключения: сессия новая, брокер
			// подписок не помнит (как прошивка в MQTT_EVENT_CONNECTED).
			go func() {
				sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				if _, err := cm.Subscribe(sctx, &paho.Subscribe{
					Subscriptions: []paho.SubscribeOptions{{Topic: commandTopic, QoS: 1}},
				}); err != nil {
					log.Warn("подписка на команды не оформлена", "err", err)
				}
			}()
		},
		OnConnectError: func(err error) { log.Warn("подключение к брокеру не удалось", "err", err) },
		ClientConfig: paho.ClientConfig{ClientID: id, OnPublishReceived: []func(paho.PublishReceived) (bool, error){
			func(pr paho.PublishReceived) (bool, error) {
				if pr.Packet.Topic != commandTopic {
					return true, nil
				}
				var c Command
				if err := json.Unmarshal(pr.Packet.Payload, &c); err != nil {
					log.Warn("команда не разбирается", "err", err)
					return true, nil
				}
				select {
				case commands <- c:
				default:
					log.Warn("очередь команд переполнена", "command_id", c.CommandID)
				}
				return true, nil
			},
		}},
	})
	if err != nil {
		return Stats{}, fmt.Errorf("sim: подключение: %w", err)
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = cm.Disconnect(dctx) //nolint:errcheck // остановка: соединение и так закрывается
	}()
	if err := cm.AwaitConnection(ctx); err != nil {
		return Stats{}, fmt.Errorf("sim: брокер недоступен: %w", err)
	}

	gen := NewGenerator(cfg.Scenario, cfg.Seed)
	start := time.Now()
	stats := Stats{Interval: cfg.Interval}
	buffer := NewBuffer(cfg.BufferSize)
	// finish — итог с состоянием буфера на момент остановки.
	finish := func() Stats {
		stats.Pending, stats.Dropped = buffer.Len(), buffer.Dropped
		return stats
	}
	telemetry := time.NewTicker(cfg.Interval)
	defer telemetry.Stop()
	heartbeat := time.NewTicker(cfg.HeartbeatInterval)
	defer heartbeat.Stop()
	drain := time.NewTicker(cfg.DrainInterval)
	defer drain.Stop()

	publish := func(topic string, body any) error {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		resp, err := cm.Publish(pctx, &paho.Publish{Topic: topic, QoS: 1, Payload: payload})
		// Отказ брокера paho возвращает и ответом, и ошибкой («error
		// publishing»): код причины проверяется первым, иначе отказ
		// неотличим от потери связи и молча пропускается.
		if resp != nil && resp.ReasonCode >= 0x80 {
			return fmt.Errorf("%w: %s, код причины 0x%02x", ErrRejected, topic, resp.ReasonCode)
		}
		if err != nil {
			// Нет связи: сообщение пропускается, autopaho переподключится.
			log.Warn("сообщение не отправлено: нет связи с брокером", "topic", topic, "err", err)
			return errSkipped
		}
		return nil
	}
	sendTelemetry := func() error {
		t := gen.Next(time.Now(), cfg.FirmwareVersion)
		if err := publish("devices/"+id+"/telemetry", t); err != nil {
			if errors.Is(err, errSkipped) {
				// Нет связи — в буфер (FR-18b): показание дойдёт с
				// отметкой «из буфера» и временем измерения.
				buffer.Push(t)
				return nil
			}
			return err
		}
		stats.Telemetry++
		log.Info("показание опубликовано", "co2_ppm", t.CO2PPM, "temperature_c", t.TemperatureC,
			"humidity_pct", t.HumidityPct)
		return nil
	}
	sendHeartbeat := func() error {
		hb := Heartbeat{SentAt: time.Now().UnixMilli(), FirmwareVersion: cfg.FirmwareVersion,
			UptimeSec: int64(time.Since(start).Seconds())}
		if err := publish("devices/"+id+"/heartbeat", hb); err != nil {
			return ignoreSkipped(err)
		}
		stats.Heartbeats++
		return nil
	}

	// Первые сообщения — сразу: устройство после включения не ждёт
	// полного интервала.
	if err := sendHeartbeat(); err != nil {
		return finish(), err
	}
	if err := sendTelemetry(); err != nil {
		return finish(), err
	}
	for cfg.Count == 0 || stats.Telemetry < cfg.Count {
		select {
		case <-ctx.Done():
			return finish(), nil
		case <-telemetry.C:
			if err := sendTelemetry(); err != nil {
				return finish(), err
			}
		case <-heartbeat.C:
			if err := sendHeartbeat(); err != nil {
				return finish(), err
			}
		case <-drain.C:
			// Досылка — самое старое показание; извлекается только после
			// подтверждения брокером (publish ждёт PUBACK).
			t, ok := buffer.Peek()
			if !ok {
				continue
			}
			if err := publish("devices/"+id+"/telemetry", t); err != nil {
				if err := ignoreSkipped(err); err != nil {
					return finish(), err
				}
				continue
			}
			buffer.Pop()
			stats.Buffered++
			if buffer.Len() == 0 {
				log.Info("буфер показаний дослан", "buffered", stats.Buffered, "dropped", buffer.Dropped)
			}
		case c := <-commands:
			ack, interval := ApplyCommand(c, time.Now())
			if interval > 0 {
				telemetry.Reset(interval)
				stats.Interval = interval
			}
			if err := publish("devices/"+id+"/commands/ack", ack); err != nil {
				// Нет связи — подтверждение не ушло; платформа повторит
				// команду при возврате на связь (она идемпотентна).
				if err := ignoreSkipped(err); err != nil {
					return finish(), err
				}
				continue
			}
			stats.Commands++
			log.Info("команда исполнена", "command_id", c.CommandID, "status", ack.Status, "interval", stats.Interval)
		}
	}
	return finish(), nil
}

// ErrRejected — брокер отверг публикацию (код причины PUBACK ≥ 0x80:
// чужой топик, превышение квоты): повтор не поможет, симулятор
// останавливается.
var ErrRejected = errors.New("sim: брокер отверг публикацию")

// errSkipped — сообщение пропущено из-за потери связи.
var errSkipped = errors.New("sim: сообщение пропущено")

func ignoreSkipped(err error) error {
	if errors.Is(err, errSkipped) {
		return nil
	}
	return err
}

func withDefaults(cfg Config) Config {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = HeartbeatPeriod
	}
	if cfg.Scenario == "" {
		cfg.Scenario = ScenarioNormal
	}
	if cfg.BufferSize <= 0 {
		cfg.BufferSize = DefaultBufferSize
	}
	if cfg.DrainInterval <= 0 {
		cfg.DrainInterval = DefaultDrainInterval
	}
	if cfg.FirmwareVersion == "" {
		cfg.FirmwareVersion = "devicesim-0.1.0"
	}
	if cfg.Seed == 0 {
		b := cfg.DeviceID
		for i := range 8 {
			cfg.Seed = cfg.Seed<<8 | uint64(b[i])
		}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return cfg
}
