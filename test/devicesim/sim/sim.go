// Package sim — симулятор тестового устройства (R0.3.10): публикует
// показания и признак живости по MQTT 5 в слушатель устройств EMQX с
// токеном тестового контура (alveola device token, R0.3.3) — так же, как
// прошивка ESP32-S3 (firmware/alveola-device).
//
// Используется вручную (test/devicesim, команда devicesim), в
// интеграционных тестах приложения и в наборах R0.10.2 (E2E в staging) и
// R0.10.3 (нагрузка: много симуляторов в одном процессе).
package sim

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/url"
	"strings"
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
	// BrokerURL — слушатель устройств: mqtt://host:1883.
	BrokerURL string
	// DeviceID — идентификатор устройства: идентификатор клиента MQTT,
	// имя пользователя и subject токена.
	DeviceID uuid.UUID
	// Token — пароль из вывода alveola device token.
	Token string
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
	// Logger — журнал; nil — slog.Default().
	Logger *slog.Logger
}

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

// Credentials — устройство и токен из вывода alveola device token.
type Credentials struct {
	DeviceID uuid.UUID
	Token    string
}

// ParseTokenOutput разбирает вывод alveola device token (строки «ключ:
// значение»): device_id и password.
func ParseTokenOutput(r io.Reader) (Credentials, error) {
	var c Credentials
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 64*1024)
	for sc.Scan() {
		key, value, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "device_id":
			id, err := uuid.Parse(value)
			if err != nil {
				return Credentials{}, fmt.Errorf("device_id: %w", err)
			}
			c.DeviceID = id
		case "password":
			c.Token = value
		}
	}
	if err := sc.Err(); err != nil {
		return Credentials{}, err
	}
	if c.DeviceID == uuid.Nil || c.Token == "" {
		return Credentials{}, errors.New("в выводе alveola device token нет device_id или password")
	}
	return c, nil
}

// Stats — итог работы симулятора.
type Stats struct {
	Telemetry  int
	Heartbeats int
}

// Run подключается к брокеру и публикует показания и признак живости до
// отмены ctx или до публикации Count показаний. Публикация — QoS 1:
// отказ брокера (код причины PUBACK ≥ 0x80 — например, чужой топик) —
// ошибка ErrRejected. Потеря связи — повторное подключение autopaho;
// сообщения, пришедшиеся на перерыв, пропускаются (буфер устройства — R1)
// и в Stats не учитываются.
func Run(ctx context.Context, cfg Config) (Stats, error) {
	cfg = withDefaults(cfg)
	if cfg.DeviceID == uuid.Nil || cfg.Token == "" {
		return Stats{}, errors.New("sim: нужны device_id и токен")
	}
	broker, err := url.Parse(cfg.BrokerURL)
	if err != nil {
		return Stats{}, fmt.Errorf("sim: адрес брокера: %w", err)
	}
	log := cfg.Logger.With("device_id", cfg.DeviceID)
	id := cfg.DeviceID.String()

	cm, err := autopaho.NewConnection(ctx, autopaho.ClientConfig{
		ServerUrls: []*url.URL{broker},
		KeepAlive:  60,
		// Новая сессия при каждом подключении: подписок у устройства нет
		// (команды — R0.5.x), хранить нечего.
		CleanStartOnInitialConnection: true,
		ReconnectBackoff:              autopaho.NewConstantBackoff(2 * time.Second),
		ConnectTimeout:                10 * time.Second,
		ConnectUsername:               id,
		ConnectPassword:               []byte(cfg.Token),
		OnConnectionUp: func(*autopaho.ConnectionManager, *paho.Connack) {
			log.Info("подключено к брокеру", "broker", broker.Redacted())
		},
		OnConnectError: func(err error) { log.Warn("подключение к брокеру не удалось", "err", err) },
		ClientConfig:   paho.ClientConfig{ClientID: id},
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
	var stats Stats
	telemetry := time.NewTicker(cfg.Interval)
	defer telemetry.Stop()
	heartbeat := time.NewTicker(cfg.HeartbeatInterval)
	defer heartbeat.Stop()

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
			return ignoreSkipped(err)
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
		return stats, err
	}
	if err := sendTelemetry(); err != nil {
		return stats, err
	}
	for cfg.Count == 0 || stats.Telemetry < cfg.Count {
		select {
		case <-ctx.Done():
			return stats, nil
		case <-telemetry.C:
			if err := sendTelemetry(); err != nil {
				return stats, err
			}
		case <-heartbeat.C:
			if err := sendHeartbeat(); err != nil {
				return stats, err
			}
		}
	}
	return stats, nil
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
