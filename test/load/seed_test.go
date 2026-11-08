//go:build load

package load

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"html"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	devicerepo "alveola/internal/device/identity/adapter/repo"
	"alveola/internal/device/identity/app/batch"
	provisioningrepo "alveola/internal/device/provisioning/adapter/repo"
	"alveola/internal/device/provisioning/adapter/stepca"
	provisioningapp "alveola/internal/device/provisioning/app"
	"alveola/internal/device/provisioning/app/pki"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

// TestMain не поднимает контейнеров: испытание идёт против развёрнутого
// стенда.

// loadEnv — параметр испытания из переменной LOAD_* либо значение по
// умолчанию (профиль NFR-PERF-4 и локальное окружение make up).
func loadEnv(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

func loadInt(t *testing.T, name string, def int) int {
	t.Helper()
	v, err := strconv.Atoi(loadEnv(name, strconv.Itoa(def)))
	require.NoError(t, err, name)
	return v
}

func loadFloat(t *testing.T, name string, def float64) float64 {
	t.Helper()
	v, err := strconv.ParseFloat(loadEnv(name, strconv.FormatFloat(def, 'f', -1, 64)), 64)
	require.NoError(t, err, name)
	return v
}

func loadDuration(t *testing.T, name string, def time.Duration) time.Duration {
	t.Helper()
	v, err := time.ParseDuration(loadEnv(name, def.String()))
	require.NoError(t, err, name)
	return v
}

// seedPath — файл подготовки (относительно каталога пакета: go test
// запускает тест в test/load).
func seedPath() string { return loadEnv("LOAD_SEED_FILE", "../../dist/load/seed.json") }

// owner — владелец организации в браузере с сессией BFF.
type owner struct {
	base string
	b    *testkit.Browser
}

// api — запрос веб-клиента: изменяющим — Origin, X-CSRF-Token и
// Idempotency-Key (R0.4.2, R0.4.3); ответ с ожидаемым кодом разбирается в
// out.
func (o owner) api(t *testing.T, method, path, body string, want int, out any) {
	t.Helper()
	p := throttled(t, o.b, func() *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), method, o.base+path, strings.NewReader(body))
		require.NoError(t, err)
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", o.base)
			req.Header.Set("Idempotency-Key", uuid.NewString())
			req.Header.Set("X-CSRF-Token", o.csrf(t))
		}
		return req
	})
	require.Equal(t, want, p.StatusCode, "%s %s: %s", method, path, p.Body)
	if out != nil {
		require.NoError(t, json.Unmarshal([]byte(p.Body), out), p.Body)
	}
}

// apiAuthz — api для запроса, право на который даёт только что созданное
// отношение (привязанное устройство): с движком Permify (authz.engine:
// permify — staging, values-staging.yaml) до прихода отношения
// публикатором (R1.3.2, доли секунды) ответ — 404, поэтому 403 и 404
// повторяются до 10 с.
func (o owner) apiAuthz(t *testing.T, method, path, body string, want int, out any) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		p := throttled(t, o.b, func() *http.Request {
			req, err := http.NewRequestWithContext(t.Context(), method, o.base+path, strings.NewReader(body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", o.base)
			req.Header.Set("Idempotency-Key", uuid.NewString())
			req.Header.Set("X-CSRF-Token", o.csrf(t))
			return req
		})
		if (p.StatusCode == http.StatusNotFound || p.StatusCode == http.StatusForbidden) && p.StatusCode != want &&
			time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		require.Equal(t, want, p.StatusCode, "%s %s: %s", method, path, p.Body)
		if out != nil {
			require.NoError(t, json.Unmarshal([]byte(p.Body), out), p.Body)
		}
		return
	}
}

// anonLimitWait — наибольшее ожидание отказов 429: подготовка идёт с
// одного адреса, а вход BFF, регистрация организации и приём приглашения —
// анонимные пути с пределом 10 запросов в минуту на адрес (R1.3.11).
const anonLimitWait = 5 * time.Minute

// throttled — запрос build через браузер b; ответ 429 повторяется новым
// запросом после Retry-After: подготовка соблюдает предел частоты стенда,
// а не отключает его.
func throttled(t *testing.T, b *testkit.Browser, build func() *http.Request) testkit.Page {
	t.Helper()
	deadline := time.Now().Add(anonLimitWait)
	for {
		p := b.Do(t, build())
		if p.StatusCode != http.StatusTooManyRequests || time.Now().After(deadline) {
			return p
		}
		wait, err := strconv.Atoi(p.Header.Get("Retry-After"))
		if err != nil || wait <= 0 {
			wait = 1
		}
		time.Sleep(time.Duration(wait) * time.Second)
	}
}

// throttledGet — GET через throttled.
func throttledGet(t *testing.T, b *testkit.Browser, rawURL string) testkit.Page {
	t.Helper()
	return throttled(t, b, func() *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
		require.NoError(t, err)
		return req
	})
}

// csrf — значение куки CSRF (__Host-csrf; без TLS в dev — csrf).
func (o owner) csrf(t *testing.T) string {
	t.Helper()
	for _, c := range o.b.Cookies(t, o.base) {
		if c.Name == "__Host-csrf" || c.Name == "csrf" {
			return c.Value
		}
	}
	return ""
}

// cookie — заголовок Cookie сессии для k6 и запросов отчёта.
func (o owner) cookie(t *testing.T) string {
	t.Helper()
	var parts []string
	for _, c := range o.b.Cookies(t, o.base) {
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}

var actionLink = regexp.MustCompile(`(https?://\S+/login-actions/action-token\?\S+)`)

// register — учётная запись на странице Keycloak, вход через BFF,
// организация и подтверждение адреса по ссылке из письма (как у
// пользователя, R0.10.2): организация в пробном периоде.
func register(t *testing.T, base string, kc testkit.KeycloakServer, mail testkit.MailpitServer, email, name string) (owner, string) {
	t.Helper()
	o, _ := signUp(t, base, kc, email)
	var org struct {
		ID string `json:"id"`
	}
	o.api(t, http.MethodPost, "/api/v1/organizations", `{"name":"`+name+`","ownerEmail":"`+email+`"}`, http.StatusCreated, &org)
	msgs := mail.WaitFor(t, email, 1, 2*time.Minute)
	text, err := mail.Text(t.Context(), msgs[0].ID)
	require.NoError(t, err)
	link := actionLink.FindString(text)
	require.NotEmpty(t, link, "ссылка подтверждения: %s", text)
	mb := testkit.NewBrowser(t)
	page := mb.Get(t, link)
	if confirm := regexp.MustCompile(`href="([^"]*action-token[^"]*)"`).FindStringSubmatch(page.Body); confirm != nil {
		page = mb.Get(t, html.UnescapeString(confirm[1]))
	}
	require.Less(t, page.StatusCode, 400, page.Body)
	require.Eventually(t, func() bool {
		var me map[string]any
		p := o.b.Get(t, base+"/api/v1/me")
		return p.StatusCode == http.StatusOK && json.Unmarshal([]byte(p.Body), &me) == nil &&
			me["organizationId"] == org.ID && me["emailVerified"] == true
	}, 2*time.Minute, time.Second, "организация %s в сессии", name)
	return o, org.ID
}

// signUp — учётная запись на странице Keycloak и вход через BFF: сессия
// пользователя без организации и данные входа.
func signUp(t *testing.T, base string, kc testkit.KeycloakServer, email string) (owner, testkit.Credentials) {
	t.Helper()
	o := owner{base: base, b: testkit.NewBrowser(t)}
	creds := testkit.Credentials{Email: email,
		Password: "Load-Пароль-" + uuid.NewString()[:8] + "-Aa1", FirstName: "Нагрузка", LastName: "Испытание"}
	start := throttledGet(t, o.b, base+"/api/v1/auth/login")
	require.Equal(t, http.StatusFound, start.StatusCode, start.Body)
	back := o.b.Register(t, kc, start, creds)
	require.Equal(t, http.StatusFound, throttledGet(t, o.b, back.Location()).StatusCode)
	return o, creds
}

// signIn — вход паролем в новом браузере: новая сессия BFF.
func signIn(t *testing.T, base string, kc testkit.KeycloakServer, creds testkit.Credentials) owner {
	t.Helper()
	o := owner{base: base, b: testkit.NewBrowser(t)}
	start := throttledGet(t, o.b, base+"/api/v1/auth/login")
	require.Equal(t, http.StatusFound, start.StatusCode, start.Body)
	back := o.b.Login(t, kc, start, creds)
	require.Equal(t, http.StatusFound, throttledGet(t, o.b, back.Location()).StatusCode)
	return o
}

var invitationLink = regexp.MustCompile(`/invitations/([A-Za-z0-9_-]{32,})`)

// siteMember — участник организации только с ролью наблюдателя площадки
// siteID (R1.8.6, G6-11), заведённый как у пользователей: приглашение
// владельца, письмо, регистрация, приём приглашения, роль на площадке,
// снятие роли организации (FR-7, FR-55).
func siteMember(t *testing.T, o owner, kc testkit.KeycloakServer, mail testkit.MailpitServer, orgID, siteID, email string) *SeedMember {
	t.Helper()
	org := "/api/v1/organizations/" + orgID
	o.api(t, http.MethodPost, org+"/invitations", `{"email":"`+email+`","role":"viewer"}`, http.StatusCreated, nil)
	msgs := mail.WaitFor(t, email, 1, 2*time.Minute)
	text, err := mail.Text(t.Context(), msgs[0].ID)
	require.NoError(t, err)
	token := invitationLink.FindStringSubmatch(text)
	require.NotNil(t, token, "ссылка приглашения: %s", text)

	m, creds := signUp(t, o.base, kc, email)
	var member struct {
		UserID string `json:"userId"`
	}
	m.api(t, http.MethodPost, "/api/v1/invitations/"+token[1]+"/accept", ``, http.StatusOK, &member)
	require.NotEmpty(t, member.UserID)
	o.api(t, http.MethodPut, org+"/sites/"+siteID+"/members/"+member.UserID, `{"role":"viewer"}`, http.StatusOK, nil)
	o.api(t, http.MethodPatch, org+"/members/"+member.UserID, `{"role":"none"}`, http.StatusOK, nil)
	// Смена роли организации завершает сессии участника: Gateway — по
	// событию ROLE_CHANGED, то есть асинхронно. Новый вход — после того как
	// прежняя сессия завершена, иначе запоздавшее завершение снимет и его.
	// Привязку учётной записи к организации Identity тоже выполняет по
	// событию, поэтому /me опрашивается, как это делает экран приёма.
	deadline := time.Now().Add(2 * time.Minute)
	for m.b.Get(t, o.base+"/api/v1/me").StatusCode != http.StatusUnauthorized {
		require.True(t, time.Now().Before(deadline), "сессия участника %s не завершена после смены роли", email)
		time.Sleep(time.Second)
	}
	m = signIn(t, o.base, kc, creds)
	for {
		var me struct {
			OrganizationID string `json:"organizationId"`
			OrgRole        string `json:"orgRole"`
			SiteGrants     []struct {
				SiteID string `json:"siteId"`
			} `json:"siteGrants"`
		}
		p := m.b.Get(t, o.base+"/api/v1/me")
		if p.StatusCode == http.StatusOK && json.Unmarshal([]byte(p.Body), &me) == nil &&
			me.OrganizationID == orgID && me.OrgRole == "" && len(me.SiteGrants) == 1 && me.SiteGrants[0].SiteID == siteID {
			break
		}
		require.True(t, time.Now().Before(deadline), "участник площадки %s в сессии: %d %s", email, p.StatusCode, p.Body)
		time.Sleep(time.Second)
	}
	return &SeedMember{Email: email, UserID: member.UserID, SiteID: siteID, Cookie: m.cookie(t), CSRF: m.csrf(t)}
}

// TestSeed — подготовка стенда к испытанию (make load-seed):
//
//   - LOAD_ORGS организаций (по умолчанию 15 — профиль интерфейса,
//     10-test-strategy.md, раздел 6) с владельцами, зарегистрированными
//     как пользователи (Keycloak, BFF, подтверждение адреса);
//   - LOAD_DEVICES устройств (500 — NFR-PERF-4), загруженных партией и
//     привязанных владельцами по коду поровну между организациями;
//     предел устройств пробного тарифа (5) поднимается индивидуальным
//     расширением (custom_limit_override, FR-45) — операции поддержки
//     для этого до R1.4 нет, и расширение записывается в транзакции
//     организации, как его запишет она;
//   - правило «CO₂ > 1000 ppm» на каждом устройстве без напоминаний; доля
//     LOAD_ALERTING (0,2) устройств помечается «тревожными»;
//   - профиль R1 (R1.8.6, G6-11): LOAD_SITES площадок на организацию (по
//     умолчанию 2, 0 — профиль R0 без площадок), устройства закреплены за
//     ними по очереди; в каждой организации — участник без роли
//     организации, наблюдатель первой площадки (приглашение, регистрация,
//     приём, роль на площадке). Пределы площадок и пользователей пробного
//     тарифа поднимает то же расширение;
//   - операционные сертификаты устройств (ключ ECDSA P-256 на устройство)
//     — модулем выпуска (R1.1.3) в процессе подготовки, а не точкой входа
//     устройств: её предел 60 выпусков в час на подсеть остановил бы
//     выпуск 500 сертификатов с одного адреса. Заводской сертификат
//     заменяет отпечаток-метка подготовки.
//
// Конфигурация приложения (база, crypto.hmac_key, удостоверяющий центр
// provisioning.ca_*) — переменные ALVEOLA_* (.env).
func TestSeed(t *testing.T) {
	base := strings.TrimRight(loadEnv("LOAD_BASE_URL", "http://localhost:8000"), "/")
	kc := testkit.KeycloakServer{BaseURL: strings.TrimRight(loadEnv("LOAD_KEYCLOAK_URL", "http://localhost:8180"), "/")}
	mail := testkit.MailpitServer{APIURL: strings.TrimRight(loadEnv("LOAD_MAILPIT_URL", "http://localhost:8025"), "/")}
	orgs := loadInt(t, "LOAD_ORGS", 15)
	devices := loadInt(t, "LOAD_DEVICES", 500)
	alerting := loadFloat(t, "LOAD_ALERTING", 0.2)
	sites := loadInt(t, "LOAD_SITES", 2)
	require.Positive(t, orgs)
	require.GreaterOrEqual(t, sites, 0)
	require.GreaterOrEqual(t, devices, orgs)

	cfg, err := config.Load()
	require.NoError(t, err, "конфигурация приложения (переменные ALVEOLA_* из .env)")
	pool, closePool, err := pg.New(t.Context(), cfg.PG)
	require.NoError(t, err)
	t.Cleanup(closePool)
	// Предел устройств организации — в схеме tenants. С выделением Tenant
	// (R2.5.6) у пользователя сервиса устройств (ALVEOLA_PG__DSN staging —
	// импорт и сертификаты) на неё прав нет: LOAD_TENANT_PG_DSN —
	// пользователь сервиса tenant. Без неё (локальное окружение,
	// пользователь монолита) — тот же пул.
	tenants := pool
	if dsn := loadEnv("LOAD_TENANT_PG_DSN", ""); dsn != "" {
		tcfg := cfg.PG
		tcfg.DSN = config.Secret(dsn)
		var closeTenants func()
		tenants, closeTenants, err = pg.New(t.Context(), tcfg)
		require.NoError(t, err)
		t.Cleanup(closeTenants)
	}
	mac, err := crypto.MACFromConfig(cfg.Crypto)
	require.NoError(t, err)
	issue := issuer(t, cfg, pool)

	run := strings.ToLower(uuid.NewString()[:6])
	perOrg := int(math.Ceil(float64(devices) / float64(orgs)))
	out := SeedFile{Origin: base, CreatedAt: time.Now().UTC()}
	owners := make([]owner, orgs)
	for i := range orgs {
		email := fmt.Sprintf("load-%s-%02d@example.test", run, i+1)
		o, orgID := register(t, base, kc, mail, email, fmt.Sprintf("Нагрузка %s-%02d", run, i+1))
		owners[i] = o
		tenant := uuid.MustParse(orgID)
		require.NoError(t, tenants.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `
				UPDATE tenants.tenants
				SET custom_limit_override = jsonb_build_object(
				    'device_limit', $2::int, 'site_limit', $4::int, 'user_limit', 5, 'reason_code', 'LOAD_TEST',
				    'granted_by', jsonb_build_object('type', 'PLATFORM_OPERATOR', 'id', 'loadtest'),
				    'expires_at', $3::timestamptz)
				WHERE tenant_id = $1`, tenant, perOrg, time.Now().Add(7*24*time.Hour), max(sites, 1))
			return err
		}))
		so := SeedOrganization{ID: orgID, OwnerEmail: email}
		for s := range sites {
			var site struct {
				SiteID string `json:"siteId"`
			}
			name := fmt.Sprintf("Корпус %c", 'А'+rune(s))
			o.api(t, http.MethodPost, "/api/v1/organizations/"+orgID+"/sites", `{"name":"`+name+`"}`, http.StatusCreated, &site)
			so.Sites = append(so.Sites, SeedSite{ID: site.SiteID, Name: name})
		}
		if sites > 0 {
			so.SiteMember = siteMember(t, o, kc, mail, orgID, so.Sites[0].ID,
				fmt.Sprintf("load-%s-%02d-site@example.test", run, i+1))
		}
		out.Organizations = append(out.Organizations, so)
		t.Logf("организация %d/%d: %s, площадок %d", i+1, orgs, orgID, len(so.Sites))
	}

	items := make([]batch.Item, devices)
	for i := range items {
		items[i] = batch.Item{Line: i + 2, Serial: fmt.Sprintf("LOAD-%s-%04d", strings.ToUpper(run), i+1)}
	}
	results, err := batch.New(pool, devicerepo.NewDeviceRepo(), mac, clock.System{}).Import(t.Context(), items)
	require.NoError(t, err)

	alertEvery := 0
	if alerting > 0 {
		alertEvery = int(math.Round(1 / alerting))
	}
	for i, r := range results {
		oi := i % orgs
		o := owners[oi]
		var device struct {
			DeviceID string `json:"deviceId"`
		}
		o.apiAuthz(t, http.MethodPost, "/api/v1/organizations/"+out.Organizations[oi].ID+"/devices",
			`{"serialNumber":"`+r.Serial+`","claimCode":"`+r.Code.Display()+`"}`, http.StatusCreated, &device)
		var rule struct {
			ID string `json:"id"`
		}
		o.apiAuthz(t, http.MethodPost, "/api/v1/organizations/"+out.Organizations[oi].ID+"/rules",
			`{"scope":"device","deviceId":"`+device.DeviceID+`","metric":"co2Ppm","operator":"gt","value":1000,`+
				`"forDurationSec":0,"repeatIntervalSec":0}`, http.StatusCreated, &rule)
		var siteID string
		if s := out.Organizations[oi].Sites; len(s) > 0 {
			siteID = s[(i/orgs)%len(s)].ID
			o.api(t, http.MethodPut, "/api/v1/organizations/"+out.Organizations[oi].ID+"/devices/"+device.DeviceID+"/site",
				`{"siteId":"`+siteID+`"}`, http.StatusOK, nil)
		}
		certPEM, keyPEM := issue(r.DeviceID, r.Serial)
		out.Organizations[oi].Devices = append(out.Organizations[oi].Devices, SeedDevice{
			ID: device.DeviceID, Serial: r.Serial, RuleID: rule.ID, CertPEM: certPEM, KeyPEM: keyPEM,
			Alerting: alertEvery > 0 && i%alertEvery == 0, SiteID: siteID,
		})
		if (i+1)%100 == 0 {
			t.Logf("привязано устройств: %d/%d", i+1, devices)
		}
	}
	for i := range out.Organizations {
		out.Organizations[i].Cookie = owners[i].cookie(t)
		out.Organizations[i].CSRF = owners[i].csrf(t)
	}
	require.NoError(t, out.Write(seedPath()))
	t.Logf("файл подготовки: %s (%d организаций, %d устройств)", seedPath(), orgs, devices)
}

// issuer — выпуск операционных сертификатов устройств подготовки модулем
// device/provisioning (R1.1.3) с удостоверяющим центром стенда
// (provisioning.ca_url — в staging через kubectl port-forward к step-ca,
// имя localhost входит в его dnsNames). Возвращает функцию «устройство →
// сертификат с цепочкой и ключ в PEM».
func issuer(t *testing.T, cfg config.Config, pool *pg.Pool) func(deviceID uuid.UUID, serial string) (string, string) {
	t.Helper()
	p := cfg.Provisioning
	// Пути .env (deploy/compose/pki/…) — от корня репозитория, а тест
	// выполняется в каталоге пакета.
	path := func(f string) string {
		if filepath.IsAbs(f) {
			return f
		}
		return filepath.Join("..", "..", f)
	}
	root, err := os.ReadFile(filepath.Clean(path(p.CARootFile)))
	require.NoError(t, err, "provisioning.ca_root_file")
	key, err := os.ReadFile(filepath.Clean(path(p.CAProvisionerKeyFile)))
	require.NoError(t, err, "provisioning.ca_provisioner_key_file")
	client, err := stepca.New(stepca.Config{URL: p.CAURL, RootPEM: root, Provisioner: p.CAProvisioner, Key: string(key)})
	require.NoError(t, err)
	// Подготовке нужен только выпуск: отзыва (R1.1.5) и ротации (R1.1.6)
	// она не выполняет.
	svc := provisioningapp.New(pki.NewIssuer(pool, provisioningrepo.Certificates{}, stepca.NewAuthority(client),
		p.CertificateTTL, clock.System{}, nil), nil, nil, p.MQTTURL, clock.System{})
	return func(deviceID uuid.UUID, serial string) (string, string) {
		devKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		csr, err := sim.CSR(devKey, deviceID)
		require.NoError(t, err)
		res, err := svc.IssueCertificate(t.Context(), provisioningport.IssueCertificateRequest{
			CSR: csr, DeviceID: deviceID, SerialNumber: serial,
			FactoryCertFingerprintSHA256: sha256.Sum256([]byte("load-seed:" + serial)),
		})
		require.NoError(t, err, "выпуск сертификата устройства %s", deviceID)
		der, err := x509.MarshalPKCS8PrivateKey(devKey)
		require.NoError(t, err)
		return res.OperationalCertificatePEM, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	}
}
