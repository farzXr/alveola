//go:build e2e && restore

package e2e

import (
	"encoding/csv"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

// Учебное восстановление (R0.10.4; 16-roadmap-backlog.md, раздел 4.2:
// «восстановление из резервной копии проверено учебным восстановлением»).
// Три шага между операциями deploy/staging/restore.sh, вызываемые
// make restore-drill:
//
//  1. TestRestoreDrill_Seed — до копии: учётная запись Keycloak,
//     организация с подтверждённым адресом владельца, устройство и три
//     показания;
//  2. TestRestoreDrill_Marker — после копии и до уничтожения: правило и
//     ещё три показания, которых в копии нет;
//  3. TestRestoreDrill_Verify — после восстановления на момент копии
//     (RESTORE_TARGET=backup): вход тем же паролем (база Keycloak
//     восстановлена), адрес владельца в перечне участников расшифрован
//     (FR-28c: шифротекст ключом организации, ключ организации обёрнут
//     мастер-ключом, который в копию не входит), показания до копии на
//     месте, а записанное после неё отсутствует; новое показание
//     принимается — конвейер работает на восстановленных хранилищах.
//
// Учебное восстановление на момент времени (R1.8.2, make pitr-drill) —
// после того же TestRestoreDrill_Seed и копии:
//
//  1. TestPITRDrill_Before — правило «до момента»; момент восстановления
//     — сразу после его фиксации, архив журнала закрывается
//     (restore.sh archive-now);
//  2. TestPITRDrill_After — правило «после момента», журнал снова
//     закрывается: в архиве есть транзакции позже момента, иначе
//     восстановление не узнало бы, где остановиться;
//  3. TestPITRDrill_Verify — после RESTORE_TARGET=time: правило «до» на
//     месте, «после» — нет (PostgreSQL восстановлен на момент между ними,
//     а не на момент копии и не на конец архива), вход, расшифровка адреса
//     и приём работают.
//
// Состояние между шагами — файл E2E_RESTORE_STATE (dist/restore/state.json).
// Тег restore: make test-e2e эти тесты не запускает.

// drillState — то, что знает оператор учебного восстановления о
// синтетической организации.
type drillState struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	OrgID    string `json:"orgId"`
	DeviceID string `json:"deviceId"`
	// CertPEM, KeyPEM — операционный сертификат устройства и его ключ:
	// выпущены до копии и после восстановления действуют (база step-ca и
	// реестр сертификатов — в той же копии PostgreSQL, R1.1.1).
	CertPEM string `json:"certPem"`
	KeyPEM  string `json:"keyPem"`
	// SeededFrom — время первой публикации до копии; Seeded — число
	// показаний до копии.
	SeededFrom time.Time `json:"seededFrom"`
	Seeded     int       `json:"seeded"`
	// MarkerFrom — время первой публикации после копии, MarkerRuleID —
	// правило, созданное после копии.
	MarkerFrom   time.Time `json:"markerFrom"`
	MarkerRuleID string    `json:"markerRuleId"`
	// PITRBeforeRuleID, PITRTarget, PITRAfterRuleID — учение на момент
	// времени (R1.8.2): правило до момента, сам момент (RFC 3339, UTC) и
	// правило после него.
	PITRBeforeRuleID string    `json:"pitrBeforeRuleId,omitempty"`
	PITRTarget       time.Time `json:"pitrTarget,omitzero"`
	PITRAfterRuleID  string    `json:"pitrAfterRuleId,omitempty"`
}

func statePath() string {
	if p := os.Getenv("E2E_RESTORE_STATE"); p != "" {
		return p
	}
	return "../../dist/restore/state.json"
}

func saveState(t *testing.T, s drillState) {
	t.Helper()
	// #nosec G117 -- пароль одноразовой синтетической учётной записи учения; файл 0600 в dist/
	b, err := json.MarshalIndent(s, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath()), 0o750))
	require.NoError(t, os.WriteFile(statePath(), b, 0o600))
}

func loadState(t *testing.T) drillState {
	t.Helper()
	b, err := os.ReadFile(statePath())
	require.NoError(t, err, "сначала TestRestoreDrill_Seed (make restore-drill)")
	var s drillState
	require.NoError(t, json.Unmarshal(b, &s))
	return s
}

// login — вход владельца через BFF паролем учётной записи Keycloak.
func login(t *testing.T, cfg config, s drillState) client {
	t.Helper()
	c := client{cfg: cfg, b: testkit.NewBrowser(t)}
	start := c.b.Get(t, cfg.BaseURL+"/api/v1/auth/login")
	require.Equal(t, http.StatusFound, start.StatusCode, start.Body)
	back := c.b.Login(t, testkit.KeycloakServer{BaseURL: cfg.KeycloakURL}, start,
		testkit.Credentials{Email: s.Email, Password: s.Password})
	callback := c.b.Get(t, back.Location())
	require.Equal(t, http.StatusFound, callback.StatusCode, callback.Body)
	return c
}

// publish — count показаний устройства учения по его операционному
// сертификату (mTLS, R1.1.4).
func publish(t *testing.T, cfg config, s drillState, count int) {
	t.Helper()
	cfg.publishAs(t, cfg.operational(t, s.CertPEM, s.KeyPEM), sim.ScenarioNormal, count)
}

// rawPoints — моменты показаний устройства с from по текущий момент
// (разрешение raw, окно не больше суток).
func rawPoints(t *testing.T, c client, s drillState, from time.Time) []time.Time {
	t.Helper()
	q := url.Values{
		"from":       {from.UTC().Format(time.RFC3339)},
		"to":         {time.Now().Add(time.Minute).UTC().Format(time.RFC3339)},
		"resolution": {"raw"},
	}
	var h struct {
		Points []struct {
			Timestamp time.Time `json:"timestamp"`
		} `json:"points"`
	}
	c.json(t, http.MethodGet, "/api/v1/organizations/"+s.OrgID+"/devices/"+s.DeviceID+"/telemetry/history?"+q.Encode(),
		"", http.StatusOK, &h)
	out := make([]time.Time, 0, len(h.Points))
	for _, p := range h.Points {
		out = append(out, p.Timestamp)
	}
	return out
}

func TestRestoreDrill_Seed(t *testing.T) {
	cfg := loadConfig(t)
	kc := testkit.KeycloakServer{BaseURL: cfg.KeycloakURL}
	mail := testkit.MailpitServer{APIURL: cfg.MailpitURL}
	run := strings.ToLower(uuid.NewString()[:8])
	s := drillState{
		Email:    "restore-owner-" + run + "@example.test",
		Password: "Restore-Пароль-" + run + "-Aa1", // #nosec G101 -- пароль одноразовой учётной записи учения
	}

	// Учётная запись и организация — как у пользователя (TestE2E_…).
	owner := client{cfg: cfg, b: testkit.NewBrowser(t)}
	start := owner.b.Get(t, cfg.BaseURL+"/api/v1/auth/login")
	require.Equal(t, http.StatusFound, start.StatusCode, start.Body)
	back := owner.b.Register(t, kc, start, testkit.Credentials{Email: s.Email, Password: s.Password,
		FirstName: "Учебное", LastName: "Восстановление"})
	require.Equal(t, http.StatusFound, owner.b.Get(t, back.Location()).StatusCode)
	var org struct {
		ID string `json:"id"`
	}
	owner.json(t, http.MethodPost, "/api/v1/organizations",
		`{"name":"Restore `+run+`","ownerEmail":"`+s.Email+`"}`, http.StatusCreated, &org)
	s.OrgID = org.ID
	verify := mail.WaitFor(t, s.Email, 1, cfg.Wait)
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

	// Устройство: партия из одного, привязка по коду с корпуса.
	serial := "RESTORE-" + strings.ToUpper(run)
	codes := cfg.cli(t, "serial_number\n"+serial+"\n", "device", "import", "--file", "/dev/stdin")
	rows, err := csv.NewReader(strings.NewReader(codes)).ReadAll()
	require.NoError(t, err, codes)
	require.Len(t, rows, 2, codes)
	s.DeviceID = rows[1][1]
	owner.jsonAuthz(t, http.MethodPost, "/api/v1/organizations/"+org.ID+"/devices",
		`{"serialNumber":"`+serial+`","claimCode":"`+rows[1][2]+`"}`, http.StatusCreated, nil)

	// Операционный сертификат — первичным выпуском (US-301); он хранится в
	// состоянии учения и после восстановления действует.
	op := cfg.bootstrap(t, s.DeviceID, serial)
	s.CertPEM, s.KeyPEM = certPEM(op), keyPEM(t, op)

	// Три показания до копии — в ClickHouse.
	s.SeededFrom = time.Now().Add(-time.Second)
	s.Seeded = 3
	publish(t, cfg, s, s.Seeded)
	require.Eventually(t, func() bool { return len(rawPoints(t, owner, s, s.SeededFrom)) == s.Seeded },
		cfg.Wait, time.Second, "показания записаны в ClickHouse")

	saveState(t, s)
	t.Logf("организация %s, владелец %s, устройство %s: %d показаний", s.OrgID, s.Email, s.DeviceID, s.Seeded)
}

func TestRestoreDrill_Marker(t *testing.T) {
	cfg := loadConfig(t)
	s := loadState(t)
	owner := login(t, cfg, s)

	// Правило и показания после копии: восстановление на момент копии
	// обязано их потерять — так видно, что восстановлена именно копия.
	var rule struct {
		ID string `json:"id"`
	}
	owner.json(t, http.MethodPost, "/api/v1/organizations/"+s.OrgID+"/rules",
		`{"scope":"device","deviceId":"`+s.DeviceID+`","metric":"co2Ppm","operator":"gt","value":4321,"forDurationSec":0}`,
		http.StatusCreated, &rule)
	s.MarkerRuleID = rule.ID
	s.MarkerFrom = time.Now().Add(-time.Second)
	publish(t, cfg, s, 3)
	require.Eventually(t, func() bool { return len(rawPoints(t, owner, s, s.SeededFrom)) == s.Seeded+3 },
		cfg.Wait, time.Second, "показания после копии записаны")

	saveState(t, s)
	t.Logf("после копии: правило %s и 3 показания с %s", s.MarkerRuleID, s.MarkerFrom.Format(time.RFC3339))
}

func TestRestoreDrill_Verify(t *testing.T) {
	cfg := loadConfig(t)
	s := loadState(t)

	// Приложение только что запущено заново (restore.sh): балансировщик
	// направляет запросы на новые поды не сразу.
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, cfg.BaseURL+"/api/v1/me", nil)
		if err != nil {
			return false
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		return resp.StatusCode == http.StatusUnauthorized
	}, cfg.Wait, time.Second, "API отвечает после восстановления")

	// Вход тем же паролем: учётная запись — из восстановленной базы
	// Keycloak (тот же кластер CloudNativePG, та же копия).
	owner := login(t, cfg, s)
	var me map[string]any
	owner.json(t, http.MethodGet, "/api/v1/me", "", http.StatusOK, &me)
	require.Equal(t, s.OrgID, me["organizationId"], "организация пользователя восстановлена")

	// Адрес владельца расшифрован: шифротекст и обёрнутый ключ
	// организации — из копии, мастер-ключ — из секрета кластера.
	var members struct {
		Items []struct {
			Email string `json:"email"`
			Role  string `json:"role"`
		} `json:"items"`
	}
	owner.json(t, http.MethodGet, "/api/v1/organizations/"+s.OrgID+"/members", "", http.StatusOK, &members)
	require.Len(t, members.Items, 1)
	assert.Equal(t, s.Email, members.Items[0].Email, "адрес участника расшифрован (FR-28c)")
	assert.Equal(t, "owner", members.Items[0].Role)

	// Показания до копии — на месте, после копии — нет (точка
	// восстановления — момент копии).
	points := rawPoints(t, owner, s, s.SeededFrom)
	before, after := 0, 0
	for _, p := range points {
		if p.Before(s.MarkerFrom) {
			before++
		} else {
			after++
		}
	}
	assert.Equal(t, s.Seeded, before, "показания до копии восстановлены")
	assert.Zero(t, after, "показаний после копии в восстановленной копии нет")

	// Правило, созданное после копии, отсутствует.
	p := owner.do(t, http.MethodGet, "/api/v1/organizations/"+s.OrgID+"/rules", "")
	require.Equal(t, http.StatusOK, p.StatusCode, p.Body)
	assert.NotContains(t, p.Body, s.MarkerRuleID, "правила после копии в восстановленной копии нет")

	// Конвейер работает на восстановленных хранилищах: устройство
	// разрешается из PostgreSQL, показание пишется в ClickHouse.
	resumed := time.Now().Add(-time.Second)
	publish(t, cfg, s, 1)
	require.Eventually(t, func() bool { return len(rawPoints(t, owner, s, resumed)) == 1 },
		cfg.Wait, time.Second, "новое показание после восстановления")
}

// createRule — правило устройства учения с порогом value; возвращает его
// идентификатор.
func createRule(t *testing.T, c client, s drillState, value int) string {
	t.Helper()
	var rule struct {
		ID string `json:"id"`
	}
	c.json(t, http.MethodPost, "/api/v1/organizations/"+s.OrgID+"/rules",
		`{"scope":"device","deviceId":"`+s.DeviceID+`","metric":"co2Ppm","operator":"gt","value":`+strconv.Itoa(value)+`,"forDurationSec":0}`,
		http.StatusCreated, &rule)
	return rule.ID
}

func TestPITRDrill_Before(t *testing.T) {
	cfg := loadConfig(t)
	s := loadState(t)
	owner := login(t, cfg, s)

	s.PITRBeforeRuleID = createRule(t, owner, s, 1111)
	// Момент — после ответа 201 (транзакция зафиксирована) с запасом на
	// расхождение часов стенда и узла PostgreSQL; секундная точность.
	time.Sleep(2 * time.Second)
	s.PITRTarget = time.Now().UTC().Truncate(time.Second)
	time.Sleep(2 * time.Second)
	saveState(t, s)
	t.Logf("до момента: правило %s; момент восстановления %s", s.PITRBeforeRuleID, s.PITRTarget.Format(time.RFC3339))
}

func TestPITRDrill_After(t *testing.T) {
	cfg := loadConfig(t)
	s := loadState(t)
	require.False(t, s.PITRTarget.IsZero(), "сначала TestPITRDrill_Before")
	owner := login(t, cfg, s)

	s.PITRAfterRuleID = createRule(t, owner, s, 2222)
	saveState(t, s)
	t.Logf("после момента: правило %s", s.PITRAfterRuleID)
}

func TestPITRDrill_Verify(t *testing.T) {
	cfg := loadConfig(t)
	s := loadState(t)

	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, cfg.BaseURL+"/api/v1/me", nil)
		if err != nil {
			return false
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		return resp.StatusCode == http.StatusUnauthorized
	}, cfg.Wait, time.Second, "API отвечает после восстановления")

	owner := login(t, cfg, s)
	var members struct {
		Items []struct {
			Email string `json:"email"`
		} `json:"items"`
	}
	owner.json(t, http.MethodGet, "/api/v1/organizations/"+s.OrgID+"/members", "", http.StatusOK, &members)
	require.Len(t, members.Items, 1)
	assert.Equal(t, s.Email, members.Items[0].Email, "адрес участника расшифрован (FR-28c)")

	// Точка восстановления — между правилами: «до» на месте, «после» нет.
	p := owner.do(t, http.MethodGet, "/api/v1/organizations/"+s.OrgID+"/rules", "")
	require.Equal(t, http.StatusOK, p.StatusCode, p.Body)
	assert.Contains(t, p.Body, s.PITRBeforeRuleID, "правило до момента восстановления на месте")
	assert.NotContains(t, p.Body, s.PITRAfterRuleID, "правила после момента восстановления нет")

	// Показания до копии (ClickHouse — из суточной копии) и приём новых.
	assert.GreaterOrEqual(t, len(rawPoints(t, owner, s, s.SeededFrom)), s.Seeded, "показания до копии на месте")
	resumed := time.Now().Add(-time.Second)
	publish(t, cfg, s, 1)
	require.Eventually(t, func() bool { return len(rawPoints(t, owner, s, resumed)) == 1 },
		cfg.Wait, time.Second, "новое показание после восстановления")
}
