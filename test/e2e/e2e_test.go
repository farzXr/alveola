//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"html"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

// config — адреса стенда. Все переменные обязательны: набор, молча
// пропущенный из-за незаданного адреса, давал бы зелёный выпуск без
// сквозной проверки. Префикс — E2E_, а не ALVEOLA_: служебные подкоманды
// наследуют окружение теста, а конфигурация приложения отвергает
// неизвестные ключи ALVEOLA_* (R0.2.1, fail-fast).
type config struct {
	// BaseURL — внешний адрес API (http.public_base_url стенда): с него
	// начинается вход через BFF, он же — Origin изменяющих запросов.
	BaseURL string
	// KeycloakURL — внешний адрес Keycloak (издатель токенов области без
	// /realms/...): страницы входа и регистрации.
	KeycloakURL string
	// MailpitURL — API Mailpit, куда стенд отправляет письма (staging и
	// dev; в prod Mailpit нет, и набор там не запускается).
	MailpitURL string
	// MQTTURL — слушатель устройств EMQX с mTLS (mqtts://хост:8883, R1.1.4).
	MQTTURL string
	// MQTTServerName — имя в сертификате брокера, если адрес — kubectl
	// port-forward (mqtt.staging.alveola.ru); пусто — хост адреса.
	MQTTServerName string
	// DeviceURL — точка входа устройств (https://device.staging.alveola.ru,
	// R1.1.2); DeviceServerName — имя её сертификата при port-forward.
	DeviceURL        string
	DeviceServerName string
	// PKIDir — материал PKI стенда для устройства теста: server-root.crt
	// (доверие к серверам), factory-issuing.crt и factory-issuing.key
	// (заводской центр стенда: заводской сертификат выпускается, как
	// станцией производства). Локально — deploy/compose/pki (make dev-pki).
	PKIDir string
	// CLI — команда запуска служебных подкоманд alveola с доступом к
	// базе стенда, слова через пробел (без кавычек оболочки): локально —
	// путь к bin/alveola с переменными .env, в кластере — kubectl exec.
	CLI []string
	// Wait — предел ожидания каждого асинхронного шага.
	Wait time.Duration
}

func loadConfig(t *testing.T) config {
	t.Helper()
	get := func(name string) string {
		v := strings.TrimSpace(os.Getenv(name))
		if v == "" {
			t.Fatalf("e2e: не задана переменная %s (адреса стенда — test/e2e/e2e_test.go, config)", name)
		}
		return v
	}
	c := config{
		BaseURL:     strings.TrimRight(get("E2E_BASE_URL"), "/"),
		KeycloakURL: strings.TrimRight(get("E2E_KEYCLOAK_URL"), "/"),
		MailpitURL:  strings.TrimRight(get("E2E_MAILPIT_URL"), "/"),
		MQTTURL:     get("E2E_MQTT_URL"),
		DeviceURL:   strings.TrimRight(get("E2E_DEVICE_URL"), "/"),
		PKIDir:      get("E2E_PKI_DIR"),
		CLI:         strings.Fields(get("E2E_CLI")),
		Wait:        90 * time.Second,
	}
	c.MQTTServerName = os.Getenv("E2E_MQTT_SERVER_NAME")
	c.DeviceServerName = os.Getenv("E2E_DEVICE_SERVER_NAME")
	if w := os.Getenv("E2E_WAIT"); w != "" {
		d, err := time.ParseDuration(w)
		require.NoError(t, err, "E2E_WAIT")
		c.Wait = d
	}
	return c
}

// cli выполняет служебную подкоманду alveola на стенде и возвращает её
// вывод.
func (c config) cli(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	// #nosec G204 -- команда задаёт оператор стенда (E2E_CLI), аргументы — константы теста
	cmd := exec.CommandContext(ctx, c.CLI[0], append(c.CLI[1:], args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	require.NoError(t, cmd.Run(), "alveola %s: %s", strings.Join(args, " "), stderr.String())
	return stdout.String()
}

// client — пользователь веб-клиента: браузер с сессией BFF.
type client struct {
	cfg config
	b   *testkit.Browser
}

// do — запрос веб-клиента к API: изменяющим запросам — Origin,
// X-CSRF-Token из куки и Idempotency-Key, как у клиента R0.9.1.
func (c client) do(t *testing.T, method, path, body string) testkit.Page {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, c.cfg.BaseURL+path, strings.NewReader(body))
	require.NoError(t, err)
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", c.cfg.BaseURL)
		req.Header.Set("Idempotency-Key", uuid.NewString())
		for _, ck := range c.b.Cookies(t, c.cfg.BaseURL) {
			if ck.Name == "__Host-csrf" || ck.Name == "csrf" {
				req.Header.Set("X-CSRF-Token", ck.Value)
			}
		}
	}
	return c.b.Do(t, req)
}

// json — запрос с ожидаемым кодом ответа и разбором тела.
func (c client) json(t *testing.T, method, path, body string, want int, out any) {
	t.Helper()
	p := c.do(t, method, path, body)
	require.Equal(t, want, p.StatusCode, "%s %s: %s", method, path, p.Body)
	if out != nil {
		require.NoError(t, json.Unmarshal([]byte(p.Body), out), p.Body)
	}
}

// authzWait — срок, за который новое отношение (владелец организации,
// привязанное устройство) доходит до движка прав: публикатор отношений
// переносит запись исходящей таблицы в Permify за доли секунды (R1.3.2;
// SLO публикации — 5 с, 07-slo-catalog.md).
const authzWait = 10 * time.Second

// jsonAuthz — json для запроса, право на который даёт только что
// созданное отношение. С движком Permify (authz.engine: permify —
// staging, values-staging.yaml) до прихода отношения ответ — 404, как у
// ресурса вне области действия, поэтому 403 и 404 повторяются до
// authzWait; со встроенным движком (стенд dev) первый ответ окончательный.
func (c client) jsonAuthz(t *testing.T, method, path, body string, want int, out any) {
	t.Helper()
	deadline := time.Now().Add(authzWait)
	p := c.do(t, method, path, body)
	for (p.StatusCode == http.StatusNotFound || p.StatusCode == http.StatusForbidden) && p.StatusCode != want &&
		time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		p = c.do(t, method, path, body)
	}
	require.Equal(t, want, p.StatusCode, "%s %s: %s", method, path, p.Body)
	if out != nil {
		require.NoError(t, json.Unmarshal([]byte(p.Body), out), p.Body)
	}
}

var actionLink = regexp.MustCompile(`(https?://\S+/login-actions/action-token\?\S+)`)

// Сквозной путь R0 (10-test-strategy.md, раздел 2): гость регистрирует
// учётную запись и организацию, подтверждает адрес; оператор платформы
// загружает партию из одного устройства; владелец привязывает его по
// серийному номеру и коду и заводит правило «CO₂ > 1000 ppm»; устройство
// (симулятор, R0.3.10) публикует показания выше порога; тревога видна в
// API с тем же alert_id, что в письме (TC-FR22c-01), показание — в
// текущих показаниях; письмо о тревоге приходит владельцу; подтверждение
// тревоги принимается. Задержки шагов пишутся в журнал теста.
func TestE2E_DeviceReadingAlertEmail(t *testing.T) {
	cfg := loadConfig(t)
	kc := testkit.KeycloakServer{BaseURL: cfg.KeycloakURL}
	mail := testkit.MailpitServer{APIURL: cfg.MailpitURL}
	owner := client{cfg: cfg, b: testkit.NewBrowser(t)}
	run := strings.ToLower(uuid.NewString()[:8])

	// 1. Учётная запись — на странице регистрации Keycloak, вход через BFF.
	email := "e2e-owner-" + run + "@example.test"
	password := "E2e-Пароль-" + run + "-Aa1" // #nosec G101 -- пароль одноразовой учётной записи теста
	start := owner.b.Get(t, cfg.BaseURL+"/api/v1/auth/login")
	require.Equal(t, http.StatusFound, start.StatusCode, start.Body)
	back := owner.b.Register(t, kc, start, testkit.Credentials{Email: email, Password: password,
		FirstName: "Сквозной", LastName: "Тест"})
	callback := owner.b.Get(t, back.Location())
	require.Equal(t, http.StatusFound, callback.StatusCode, callback.Body)

	// 2. Организация и подтверждение адреса по ссылке из письма Keycloak:
	// организация переходит в пробный период, в сессии — её идентификатор.
	var org struct {
		ID string `json:"id"`
	}
	owner.json(t, http.MethodPost, "/api/v1/organizations",
		`{"name":"E2E `+run+`","ownerEmail":"`+email+`"}`, http.StatusCreated, &org)
	verify := mail.WaitFor(t, email, 1, cfg.Wait)
	text, err := mail.Text(t.Context(), verify[0].ID)
	require.NoError(t, err)
	link := actionLink.FindString(text)
	require.NotEmpty(t, link, "ссылка подтверждения в письме: %s", text)
	mailBrowser := testkit.NewBrowser(t)
	page := mailBrowser.Get(t, link)
	if confirm := regexp.MustCompile(`href="([^"]*action-token[^"]*)"`).FindStringSubmatch(page.Body); confirm != nil {
		page = mailBrowser.Get(t, html.UnescapeString(confirm[1]))
	}
	require.Less(t, page.StatusCode, 400, "подтверждение адреса: %s", page.Body)
	require.Eventually(t, func() bool {
		var me map[string]any
		p := owner.do(t, http.MethodGet, "/api/v1/me", "")
		return p.StatusCode == http.StatusOK && json.Unmarshal([]byte(p.Body), &me) == nil &&
			me["organizationId"] == org.ID && me["emailVerified"] == true
	}, cfg.Wait, time.Second, "организация в сессии и адрес подтверждён")
	orgPath := "/api/v1/organizations/" + org.ID

	// Операции Notifications через Gateway. На стенде с выделенным сервисом
	// (services.notifications, R2.5.1) они идут gRPC через сетку, а адрес
	// канала сервис читает у Tenant обратным вызовом; ответы те же.
	var channels struct {
		Items []map[string]any `json:"items"`
	}
	owner.jsonAuthz(t, http.MethodGet, orgPath+"/notifications/channels", "", http.StatusOK, &channels)
	require.Len(t, channels.Items, 1, "канал адреса учётной записи")
	require.Equal(t, "email", channels.Items[0]["channel"])
	owner.json(t, http.MethodGet, orgPath+"/notifications/preferences", "", http.StatusOK, nil)
	owner.json(t, http.MethodGet, orgPath+"/notifications/log", "", http.StatusOK, nil)
	// Параметры push — ответ модуля, а не значения Gateway (R2.5.2).
	var pushConfig struct {
		CrossBorderNotice struct {
			Version string `json:"version"`
		} `json:"crossBorderNotice"`
	}
	owner.json(t, http.MethodGet, orgPath+"/notifications/push-config", "", http.StatusOK, &pushConfig)
	require.NotEmpty(t, pushConfig.CrossBorderNotice.Version)

	// 3. Партия из одного устройства (операция оператора) и привязка по
	// серийному номеру и коду с корпуса (FR-14).
	serial := "E2E-" + strings.ToUpper(run)
	codes := cfg.cli(t, "serial_number\n"+serial+"\n", "device", "import", "--file", "/dev/stdin")
	rows, err := csv.NewReader(strings.NewReader(codes)).ReadAll()
	require.NoError(t, err, codes)
	require.Len(t, rows, 2, "заголовок и одно устройство: %s", codes)
	deviceID, claimCode := rows[1][1], rows[1][2]
	var device struct {
		DeviceID string `json:"deviceId"`
		Status   string `json:"status"`
	}
	owner.jsonAuthz(t, http.MethodPost, orgPath+"/devices",
		`{"serialNumber":"`+serial+`","claimCode":"`+claimCode+`"}`, http.StatusCreated, &device)
	require.Equal(t, deviceID, device.DeviceID)
	require.Equal(t, "bound", device.Status)

	// 4. Правило «CO₂ > 1000 ppm» со срабатыванием на первом показании.
	owner.jsonAuthz(t, http.MethodPost, orgPath+"/rules",
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":0}`,
		http.StatusCreated, nil)

	// 5. US-301: устройство при первом включении получает операционный
	// сертификат по заводскому (R1.1.3) и публикует по mTLS (R1.1.4) три
	// показания выше порога (около 1400 ppm).
	op := cfg.bootstrap(t, deviceID, serial)
	published := time.Now()
	cfg.publishAs(t, op, sim.ScenarioExceed, 3)

	// 6. Тревога — в журнале организации; её идентификатор присвоил
	// Monitoring & Rules (FR-22c).
	type alert struct {
		ID          string    `json:"id"`
		DeviceID    string    `json:"deviceId"`
		State       string    `json:"state"`
		TriggeredAt time.Time `json:"triggeredAt"`
	}
	var fired alert
	require.Eventually(t, func() bool {
		var list struct {
			Items []alert `json:"items"`
		}
		p := owner.do(t, http.MethodGet, orgPath+"/alerts", "")
		if p.StatusCode != http.StatusOK || json.Unmarshal([]byte(p.Body), &list) != nil {
			return false
		}
		for _, a := range list.Items {
			if a.DeviceID == deviceID && a.State == "firing" {
				fired = a
				return true
			}
		}
		return false
	}, cfg.Wait, 500*time.Millisecond, "тревога по показанию устройства")
	t.Logf("тревога %s: %v после первой публикации", fired.ID, fired.TriggeredAt.Sub(published).Round(time.Millisecond))

	// 7. Показание — в текущих показаниях организации.
	var latest struct {
		Items []struct {
			DeviceID string  `json:"deviceId"`
			CO2      float64 `json:"co2Ppm"`
		} `json:"items"`
	}
	owner.json(t, http.MethodGet, orgPath+"/telemetry/latest?deviceIds="+deviceID, "", http.StatusOK, &latest)
	require.Len(t, latest.Items, 1)
	assert.Greater(t, latest.Items[0].CO2, 1000.0, "показание выше порога")

	// 8. Письмо о тревоге владельцу: тот же номер тревоги и устройство.
	var alertMail string
	require.Eventually(t, func() bool {
		msgs, err := mail.Search(t.Context(), "to:"+email)
		if err != nil {
			return false
		}
		for _, m := range msgs {
			if !strings.HasPrefix(m.Subject, "[Alveola]") {
				continue
			}
			if body, err := mail.Text(t.Context(), m.ID); err == nil && strings.Contains(body, fired.ID) {
				alertMail = body
				return true
			}
		}
		return false
	}, cfg.Wait, 500*time.Millisecond, "письмо о тревоге %s", fired.ID)
	assert.Contains(t, alertMail, deviceID, "устройство в письме")
	t.Logf("письмо о тревоге: %v после первой публикации", time.Since(published).Round(time.Millisecond))

	// 9. Подтверждение тревоги владельцем (FR-22a).
	var acked alert
	owner.json(t, http.MethodPost, orgPath+"/alerts/"+fired.ID+"/ack", "", http.StatusOK, &acked)
	assert.Equal(t, "acknowledged", acked.State)
}
