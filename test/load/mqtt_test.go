//go:build load

package load

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/test/devicesim/sim"
)

// recorder — что увидел генератор: подтверждённые брокером (PUBACK)
// публикации показаний с моментами подтверждения, признаки живости,
// отказы.
type recorder struct {
	mu         sync.Mutex
	telemetry  []time.Time
	heartbeats atomic.Int64
	failures   atomic.Int64
	connected  atomic.Int64
}

func (r *recorder) ack(at time.Time) {
	r.mu.Lock()
	r.telemetry = append(r.telemetry, at)
	r.mu.Unlock()
}

// loadDevice — устройство испытания.
type loadDevice struct {
	SeedDevice
	org     SeedOrganization
	phase   time.Duration // сдвиг первого показания внутри интервала
	hbPhase time.Duration // сдвиг первого признака живости
	silent  bool          // замолкает в момент silenceAt
}

// schedule — общий отсчёт испытания: устройства подключаются в течение
// десятков секунд, и сдвиги фаз отсчитываются не от подключения каждого,
// а от общего момента epoch (иначе выровненные устройства разошлись бы на
// время подключения, и пика не было бы). begin закрывается, когда epoch
// задан.
type schedule struct {
	begin chan struct{}
	epoch time.Time
}

// runDevice подключается к слушателю устройств и публикует показания
// каждые interval и признак живости каждые 30 с (FR-18, FR-18a) от общего
// отсчёта до отмены ctx. «Тревожное» устройство публикует одно показание
// выше порога (около 1400 ppm) и два ниже (около 600): превышение создаёт
// тревогу, два возвращения подряд её закрывают (возврат подтверждается со
// следующего показания, R0.7.6), и через 30 с — новая тревога.
func runDevice(ctx context.Context, broker *url.URL, d loadDevice, tlsCfg *tls.Config, interval time.Duration, sch *schedule,
	rec *recorder, connected *sync.WaitGroup) {
	var once sync.Once
	cm, err := autopaho.NewConnection(ctx, autopaho.ClientConfig{
		ServerUrls: []*url.URL{broker}, KeepAlive: 60, CleanStartOnInitialConnection: true,
		ReconnectBackoff: autopaho.NewConstantBackoff(2 * time.Second), ConnectTimeout: 15 * time.Second,
		// Устройство аутентифицирует сертификат (mTLS, R1.1.4).
		TlsCfg: tlsCfg,
		OnConnectionUp: func(*autopaho.ConnectionManager, *paho.Connack) {
			once.Do(func() { rec.connected.Add(1); connected.Done() })
		},
		// Замолкшее устройство пропадает без DISCONNECT — как при потере
		// питания или сети. Штатное отключение с R1.2.5 — уход на
		// обслуживание без тревоги о потере связи (10h/01, cleanVsAbnormal),
		// а NFR-PERF-3 измеряет именно потерю связи по порогу признака
		// живости.
		DisconnectPacketBuilder: func() *paho.Disconnect {
			if d.silent {
				return nil
			}
			return &paho.Disconnect{ReasonCode: 0}
		},
		ClientConfig: paho.ClientConfig{ClientID: d.ID},
	})
	if err != nil {
		rec.failures.Add(1)
		once.Do(connected.Done)
		return
	}
	defer func() {
		if d.silent {
			return // соединение уже брошено без DISCONNECT (DisconnectPacketBuilder)
		}
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = cm.Disconnect(dctx) //nolint:errcheck // остановка устройства
	}()
	if cm.AwaitConnection(ctx) != nil {
		once.Do(connected.Done)
		return
	}
	normal := sim.NewGenerator(sim.ScenarioNormal, uint64(time.Now().UnixNano()))
	exceed := sim.NewGenerator(sim.ScenarioExceed, uint64(time.Now().UnixNano())+1)
	publish := func(topic string, body any) bool {
		payload, err := json.Marshal(body)
		if err != nil {
			return false
		}
		pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		resp, err := cm.Publish(pctx, &paho.Publish{Topic: topic, QoS: 1, Payload: payload})
		if err != nil || (resp != nil && resp.ReasonCode >= 0x80) {
			if ctx.Err() == nil {
				rec.failures.Add(1)
			}
			return false
		}
		return true
	}
	select {
	case <-ctx.Done():
		return
	case <-sch.begin:
	}
	start := sch.epoch
	nextTel, nextHB := start.Add(d.phase), start.Add(d.hbPhase)
	readings := 0
	for {
		next := nextTel
		if nextHB.Before(next) {
			next = nextHB
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		now := time.Now()
		if !now.Before(nextHB) {
			hb := sim.Heartbeat{SentAt: now.UnixMilli(), FirmwareVersion: "loadtest-0.1.0", UptimeSec: int64(now.Sub(start).Seconds())}
			if publish("devices/"+d.ID+"/heartbeat", hb) {
				rec.heartbeats.Add(1)
			}
			nextHB = nextHB.Add(sim.HeartbeatPeriod)
		}
		if !now.Before(nextTel) {
			g := normal
			if d.Alerting && readings%3 == 0 {
				g = exceed
			}
			if publish("devices/"+d.ID+"/telemetry", g.Next(now, "loadtest-0.1.0")) {
				rec.ack(time.Now())
			}
			readings++
			nextTel = nextTel.Add(interval)
		}
	}
}

// scrape — текст /metrics служебного слушателя приложения.
//
// metricsURL — один адрес или несколько через запятую: с выделением сервисов
// (R2.5.3–R2.5.4) гистограммы приёма, тревог и уведомлений отдают разные
// процессы (telemetry-ingestion, monitoring, notification), и тексты их
// ответов склеиваются: разбор построчный, а ряды, которые читает отчёт,
// есть только у одного из процессов.
func scrape(t *testing.T, metricsURL string) string {
	t.Helper()
	var out strings.Builder
	for _, u := range strings.Split(metricsURL, ",") {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		b, err := io.ReadAll(resp.Body)
		assert.NoError(t, resp.Body.Close())
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
		out.Write(b)
		out.WriteString("\n")
	}
	return out.String()
}

// getJSON — запрос владельца организации к API по сессии из файла
// подготовки.
func getJSON(t *testing.T, base string, org SeedOrganization, path string, out any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+path, nil)
	require.NoError(t, err)
	req.Header.Set("Cookie", org.Cookie)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, b)
	require.NoError(t, json.Unmarshal(b, out), string(b))
}

// offlineDetection — задержка обнаружения потери связи устройством по
// часам сервера: от приёма последнего признака живости (lastSeenAt,
// Device Runtime) до фиксации тревоги о потере связи (triggeredAt,
// R0.7.7). Тревога создаётся после перехода в OFFLINE и доставки
// события, поэтому оценка сверху; ноль — тревоги нет.
func offlineDetection(t *testing.T, base string, d loadDevice) (time.Duration, bool) {
	t.Helper()
	var status struct {
		LastSeenAt *time.Time `json:"lastSeenAt"`
		Status     string     `json:"status"`
	}
	getJSON(t, base, d.org, "/api/v1/organizations/"+d.org.ID+"/devices/"+d.ID+"/status", &status)
	var alerts struct {
		Items []struct {
			Kind        string    `json:"kind"`
			TriggeredAt time.Time `json:"triggeredAt"`
		} `json:"items"`
	}
	getJSON(t, base, d.org, "/api/v1/organizations/"+d.org.ID+"/alerts?deviceId="+d.ID, &alerts)
	if status.LastSeenAt == nil {
		return 0, false
	}
	for _, a := range alerts.Items {
		if a.Kind == "deviceOffline" && a.TriggeredAt.After(*status.LastSeenAt) {
			return a.TriggeredAt.Sub(*status.LastSeenAt), true
		}
	}
	return 0, false
}

// TestMQTTLoad — профиль соответствия NFR-PERF-4 (10-test-strategy.md,
// раздел 6): устройства файла подготовки публикуют показания с
// интервалом LOAD_INTERVAL (10 с — минимальный по FR-18) и признак
// живости каждые 30 с; LOAD_ALIGNED-доля устройств выровнена так, что в
// одну секунду интервала приходит LOAD_PEAK (150) показаний при среднем
// 50/с. В момент LOAD_SILENCE_AT LOAD_SILENCE устройств замолкает. Отчёт:
//
//   - NFR-PERF-1 — P95 гистограммы alveola_pipeline_alert_latency_seconds
//     (received_at → фиксация тревоги) за окно после прогрева,
//     TC-NFR-PERF1-01: сквозная гистограмма, а не сумма стадий;
//   - NFR-PERF-3 — задержка «последний признак живости → тревога о
//     потере связи» по замолкшим устройствам, худший случай
//     (TC-NFR-PERF3-01, TC-FR23-01: 90 с + 3 с);
//   - справочно: NFR-PERF-2 (тревога → приём письма провайдером),
//     задержка записи в ClickHouse, сохранность показаний (NFR-REL-1:
//     подтверждено брокером / обработано конвейером).
//
// Тест падает, если P95 NFR-PERF-1 больше 5 с или обнаружение потери
// связи хотя бы одного устройства дольше 93 с.
func TestMQTTLoad(t *testing.T) {
	seed, err := ReadSeedFile(seedPath())
	require.NoError(t, err)
	base := strings.TrimRight(loadEnv("LOAD_BASE_URL", seed.Origin), "/")
	broker, err := url.Parse(loadEnv("LOAD_MQTT_URL", "mqtts://localhost:8883"))
	require.NoError(t, err)
	// Доверие к сертификату брокера — корень серверов стенда (R1.1.1);
	// имя — mqtt.<домен>, если адрес — kubectl port-forward.
	roots := x509.NewCertPool()
	rootPEM, err := os.ReadFile(filepath.Clean(loadEnv("LOAD_SERVER_ROOT", "../../deploy/compose/pki/server-root.crt")))
	require.NoError(t, err, "LOAD_SERVER_ROOT")
	require.True(t, roots.AppendCertsFromPEM(rootPEM))
	serverName := os.Getenv("LOAD_MQTT_SERVER_NAME")
	metricsURL := loadEnv("LOAD_METRICS_URL", "http://localhost:9090/metrics")
	interval := loadDuration(t, "LOAD_INTERVAL", 10*time.Second)
	duration := loadDuration(t, "LOAD_DURATION", 6*time.Minute)
	warmup := loadDuration(t, "LOAD_WARMUP", time.Minute)
	silenceAt := loadDuration(t, "LOAD_SILENCE_AT", 2*time.Minute)
	silence := loadInt(t, "LOAD_SILENCE", 20)
	peak := loadFloat(t, "LOAD_PEAK", 150)
	require.Greater(t, silenceAt, warmup, "устройства замолкают после прогрева")
	require.GreaterOrEqual(t, duration, silenceAt+100*time.Second,
		"после замолкания нужно не меньше 100 с: порог 85 с + обход 5 с + доставка события")

	var devices []loadDevice
	for _, o := range seed.Organizations {
		for _, d := range o.Devices {
			devices = append(devices, loadDevice{SeedDevice: d, org: o})
		}
	}
	require.NotEmpty(t, devices, "в файле подготовки нет устройств")
	aligned := AlignedForPeak(len(devices), interval, peak)
	phases := Phases(len(devices), aligned, interval)
	hbPhases := Phases(len(devices), 0, sim.HeartbeatPeriod)
	quiet := 0
	for i := range devices {
		// Сдвиги признака живости переставлены (шаг 7 по кругу), чтобы
		// выровненные по показаниям устройства не слали признак живости в
		// одни и те же секунды; при n, кратном 7, сдвиги повторяются —
		// для нагрузки это безразлично.
		devices[i].phase, devices[i].hbPhase = phases[i], hbPhases[(i*7)%len(devices)]
		// Замолкают «спокойные» устройства из конца перечня: тревоги по
		// порогу у них нет, а выровненные по фазе — в начале.
		j := len(devices) - 1 - i
		if quiet < silence && !devices[j].Alerting {
			devices[j].silent = true
			quiet++
		}
	}

	rec := &recorder{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	silenceCtx, silenceNow := context.WithCancel(ctx)
	defer silenceNow()
	var connected, done sync.WaitGroup
	connected.Add(len(devices))
	sch := &schedule{begin: make(chan struct{})}
	connecting := time.Now()
	for _, d := range devices {
		done.Add(1)
		dctx := ctx
		if d.silent {
			dctx = silenceCtx
		}
		tlsCfg := deviceTLS(t, d.SeedDevice, roots, serverName)
		go func() {
			defer done.Done()
			runDevice(dctx, broker, d, tlsCfg, interval, sch, rec, &connected)
		}()
	}
	connected.Wait()
	t.Logf("подключено устройств: %d из %d за %v", rec.connected.Load(), len(devices), time.Since(connecting).Round(time.Second))
	start := time.Now().Add(time.Second)
	sch.epoch = start
	close(sch.begin)

	sleepUntil := func(at time.Time) {
		select {
		case <-ctx.Done():
		case <-time.After(time.Until(at)):
		}
	}
	sleepUntil(start.Add(warmup))
	measureFrom := time.Now()
	before := scrape(t, metricsURL)
	sleepUntil(start.Add(silenceAt))
	silenceNow()
	t.Logf("замолкло устройств: %d", quiet)
	sleepUntil(start.Add(duration))
	measureTo := time.Now()
	after := scrape(t, metricsURL)
	cancel()
	done.Wait()

	hist := func(name string) Histogram {
		b, err := ParseHistogram(before, name)
		require.NoError(t, err)
		a, err := ParseHistogram(after, name)
		require.NoError(t, err)
		return a.Sub(b)
	}
	alert := hist("alveola_pipeline_alert_latency_seconds")
	notify := hist("alveola_pipeline_notification_latency_seconds")
	store := hist("alveola_ingestion_store_latency_seconds")
	validated := SumSamples(after, "alveola_ingestion_messages_total", `result="validated"`) -
		SumSamples(before, "alveola_ingestion_messages_total", `result="validated"`)

	rec.mu.Lock()
	acks := rec.telemetry
	rec.mu.Unlock()
	avg, peakSeen := RateStats(acks, measureFrom, measureTo)
	inWindow := 0
	for _, a := range acks {
		if !a.Before(measureFrom) && a.Before(measureTo) {
			inWindow++
		}
	}

	var detections []time.Duration
	missing := 0
	for _, d := range devices {
		if !d.silent {
			continue
		}
		if dt, ok := offlineDetection(t, base, d); ok {
			detections = append(detections, dt)
		} else {
			missing++
		}
	}

	sec := func(v float64) string {
		if math.IsNaN(v) {
			return "—"
		}
		return fmt.Sprintf("%.2f с", v)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## Отчёт нагрузочного испытания (профиль соответствия NFR-PERF-4)\n\n")
	fmt.Fprintf(&b, "Стенд: %s, брокер %s; начало %s, окно измерения %v (после прогрева %v).\n\n",
		base, broker.Redacted(), start.UTC().Format(time.RFC3339), measureTo.Sub(measureFrom).Round(time.Second), warmup)
	fmt.Fprintf(&b, "| Показатель | Значение |\n|---|---|\n")
	fmt.Fprintf(&b, "| Организаций / устройств | %d / %d (подключено %d) |\n", len(seed.Organizations), len(devices), rec.connected.Load())
	fmt.Fprintf(&b, "| Интервал показаний / признака живости | %v / %v |\n", interval, sim.HeartbeatPeriod)
	fmt.Fprintf(&b, "| Выровнено по фазе (пик) | %d устройств (расчётный пик %.0f/с) |\n", aligned, peak)
	fmt.Fprintf(&b, "| Показаний, подтверждённых брокером, в окне | %d: в среднем %.1f/с, пик %.0f/с |\n", inWindow, avg, peakSeen)
	fmt.Fprintf(&b, "| Обработано конвейером (validated) в окне | %.0f |\n", validated)
	fmt.Fprintf(&b, "| Признаков живости / отказов публикации | %d / %d |\n", rec.heartbeats.Load(), rec.failures.Load())
	fmt.Fprintf(&b, "| **NFR-PERF-1**: приём → тревога, P50 / P95 / P99 (тревог) | %s / **%s** / %s (%.0f) — норма P95 ≤ 5 с, внутренняя цель 4 с |\n",
		sec(alert.Quantile(0.5)), sec(alert.Quantile(0.95)), sec(alert.Quantile(0.99)), alert.Count)
	fmt.Fprintf(&b, "| **NFR-PERF-3**: последний признак живости → тревога о потере связи, P50 / P95 / макс. (устройств) | %s / **%s** / %s (%d, без тревоги %d) — норма ≤ 90 с (+3 с, TC-FR23-01) |\n",
		Percentile(detections, 0.5).Round(100*time.Millisecond), Percentile(detections, 0.95).Round(100*time.Millisecond),
		Percentile(detections, 1).Round(100*time.Millisecond), len(detections), missing)
	fmt.Fprintf(&b, "| Справочно NFR-PERF-2: тревога → приём письма, P95 | %s (%.0f) |\n", sec(notify.Quantile(0.95)), notify.Count)
	fmt.Fprintf(&b, "| Справочно: приём → запись в ClickHouse, P95 | %s (%.0f) |\n", sec(store.Quantile(0.95)), store.Count)
	report := b.String()
	t.Log("\n" + report)
	path := loadEnv("LOAD_REPORT_FILE", "../../dist/load/report.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(report), 0o600))

	assert.Equal(t, int64(len(devices)), rec.connected.Load(), "все устройства подключились")
	require.Positive(t, alert.Count, "под нагрузкой создавались тревоги")
	assert.LessOrEqual(t, alert.Quantile(0.95), 5.0, "NFR-PERF-1: P95 приём → тревога")
	assert.Zero(t, missing, "у каждого замолкшего устройства — тревога о потере связи")
	assert.LessOrEqual(t, Percentile(detections, 1), 93*time.Second, "NFR-PERF-3: худший случай обнаружения")
}

// deviceTLS — операционный сертификат устройства из файла подготовки и
// доверие к сертификату брокера.
func deviceTLS(t *testing.T, d SeedDevice, roots *x509.CertPool, serverName string) *tls.Config {
	t.Helper()
	cert, err := tls.X509KeyPair([]byte(d.CertPEM), []byte(d.KeyPEM))
	require.NoError(t, err, "сертификат устройства %s (make load-seed)", d.ID)
	return &tls.Config{RootCAs: roots, ServerName: serverName, Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
}
