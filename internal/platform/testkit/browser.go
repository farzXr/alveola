package testkit

import (
	"crypto/hmac"
	"crypto/rand"

	// #nosec G505 -- HMAC-SHA1 задан RFC 6238 (TOTP) и политикой OTP области, это не хеш паролей
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// Browser — браузер для сценариев входа: хранит куки, не следует
// перенаправлениям сам (тест видит каждый шаг) и заполняет формы страниц
// Keycloak — входа, второго фактора и регистрации (R0.4.1).
//
// Куки с атрибутом Secure хранятся и отправляются и по http: Keycloak и
// BFF выставляют Secure (кука __Host- без него не принимается), а тесты
// работают без TLS. Настоящий браузер поступает так же для
// http://localhost — источник считается безопасным.
type Browser struct {
	client *http.Client

	mu      sync.Mutex
	otpStep map[string]int64
}

// NewBrowser возвращает браузер с пустым хранилищем кук.
func NewBrowser(t testing.TB) *Browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("testkit: хранилище кук: %v", err)
	}
	return &Browser{
		client: &http.Client{
			Jar:     secureAsHTTP{jar},
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		otpStep: map[string]int64{},
	}
}

// secureAsHTTP — хранилище кук, для которого http-адрес равнозначен
// https: стандартный cookiejar не отправляет куку с Secure по http.
type secureAsHTTP struct{ jar *cookiejar.Jar }

func (j secureAsHTTP) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.jar.SetCookies(asHTTPS(u), cookies)
}

func (j secureAsHTTP) Cookies(u *url.URL) []*http.Cookie { return j.jar.Cookies(asHTTPS(u)) }

func asHTTPS(u *url.URL) *url.URL {
	if u.Scheme != "http" {
		return u
	}
	c := *u
	c.Scheme = "https"
	return &c
}

// Cookies — куки браузера для адреса rawURL.
func (b *Browser) Cookies(t testing.TB, rawURL string) []*http.Cookie {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("testkit: адрес %q: %v", rawURL, err)
	}
	return b.client.Jar.Cookies(u)
}

// Do выполняет запрос с куками браузера и возвращает ответ с прочитанным
// телом: тело закрыто, его копия — в Page.Body.
func (b *Browser) Do(t testing.TB, req *http.Request) Page {
	t.Helper()
	// Внутренний адрес тестового Keycloak (область корпоративного
	// провайдера, CorporateIdP) — на адрес хоста; куки от порта не зависят.
	if req.URL.Scheme+"://"+req.URL.Host == KeycloakInternalURL {
		kc, err := kcStart()
		if err != nil {
			t.Fatalf("testkit: Keycloak: %v", err)
		}
		base, err := url.Parse(kc.BaseURL)
		if err != nil {
			t.Fatalf("testkit: адрес Keycloak: %v", err)
		}
		req.URL.Host, req.Host = base.Host, base.Host
	}
	resp, err := b.client.Do(req)
	if err != nil {
		t.Fatalf("testkit: %s %s: %v", req.Method, req.URL, err)
	}
	raw, err := io.ReadAll(resp.Body)
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		t.Fatalf("testkit: %s %s: тело ответа: %v", req.Method, req.URL, err)
	}
	return Page{Response: resp, Body: string(raw)}
}

// Get — GET с куками браузера.
func (b *Browser) Get(t testing.TB, rawURL string) Page {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("testkit: GET %s: %v", rawURL, err)
	}
	return b.Do(t, req)
}

// PostForm — POST формы с куками браузера.
func (b *Browser) PostForm(t testing.TB, rawURL string, form url.Values) Page {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, rawURL, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("testkit: POST %s: %v", rawURL, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return b.Do(t, req)
}

// Page — ответ с прочитанным телом.
type Page struct {
	*http.Response
	Body string
}

// Resolve — адрес ref (ссылка или действие формы страницы) относительно
// адреса страницы: Keycloak даёт и абсолютные, и относительные ссылки.
func (p Page) Resolve(ref string) string {
	u, err := url.Parse(ref)
	if err != nil || p.Response == nil || p.Request == nil {
		return ref
	}
	return p.Request.URL.ResolveReference(u).String()
}

// Location — адрес перенаправления относительно запрошенного адреса;
// пусто — ответ не перенаправление.
func (p Page) Location() string {
	loc, err := p.Response.Location()
	if err != nil {
		return ""
	}
	return loc.String()
}

// Credentials — данные, которые пользователь вводит на страницах
// Keycloak.
type Credentials struct {
	Email    string
	Password string
	// OTPSecret — секрет TOTP; нужен, если область спросит одноразовый
	// код.
	OTPSecret string
	// FirstName, LastName — для формы регистрации.
	FirstName string
	LastName  string
}

// Login проходит вход в Keycloak, начиная со страницы start (ответ на
// запрос авторизации либо на перенаправление к нему): следует
// перенаправлениям внутри Keycloak, заполняет формы входа и второго
// фактора и возвращает первое перенаправление ИЗ Keycloak — на адрес
// возврата клиента с кодом авторизации. Вход через корпоративного
// провайдера (kc_idp_hint) проходит так же: страница входа — его области.
func (b *Browser) Login(t testing.TB, kc KeycloakServer, start Page, c Credentials) Page {
	t.Helper()
	return b.walk(t, kc, start, c, false)
}

// Register проходит самостоятельную регистрацию в управляемой области: со
// страницы входа переходит по ссылке «Регистрация», заполняет форму и
// возвращает перенаправление из Keycloak (как Login).
func (b *Browser) Register(t testing.TB, kc KeycloakServer, start Page, c Credentials) Page {
	t.Helper()
	return b.walk(t, kc, start, c, true)
}

// walk — общий обход страниц Keycloak. Шагов не больше десяти: зацикленный
// обход (неверный пароль, повтор страницы) иначе висел бы до тайм-аута
// теста.
func (b *Browser) walk(t testing.TB, kc KeycloakServer, p Page, c Credentials, register bool) Page {
	t.Helper()
	var sentPassword, sentOTP bool
	for range 10 {
		switch {
		case p.StatusCode >= 300 && p.StatusCode < 400:
			// Перенаправление к корпоративному провайдеру — другой области
			// того же Keycloak по внутреннему адресу (CorporateIdP, R1.8.3).
			loc := kc.toBaseURL(p.Location())
			if !strings.HasPrefix(loc, kc.BaseURL+"/") {
				return p
			}
			p = b.Get(t, loc)
		case p.StatusCode != http.StatusOK:
			t.Fatalf("testkit: Keycloak ответил %d: %s", p.StatusCode, feedback(p.Body))
		case register && strings.Contains(p.Body, `name="password-confirm"`):
			register = false
			p = b.PostForm(t, p.Resolve(formAction(t, p.Body)), url.Values{
				"email": {c.Email}, "firstName": {c.FirstName}, "lastName": {c.LastName},
				"password": {c.Password}, "password-confirm": {c.Password},
			})
		case register:
			link := registrationLink.FindStringSubmatch(p.Body)
			if link == nil {
				t.Fatalf("testkit: на странице входа нет ссылки на регистрацию (registrationAllowed области?)")
			}
			p = b.Get(t, p.Resolve(html.UnescapeString(link[1])))
		case strings.Contains(p.Body, `name="password"`):
			// Повторная форма входа — пароль не принят.
			if sentPassword {
				t.Fatalf("testkit: Keycloak отклонил вход: %s", feedback(p.Body))
			}
			sentPassword = true
			p = b.PostForm(t, p.Resolve(formAction(t, p.Body)), url.Values{"username": {c.Email}, "password": {c.Password}})
		case strings.Contains(p.Body, `name="otp"`):
			if c.OTPSecret == "" {
				t.Fatalf("testkit: Keycloak запросил одноразовый код, а секрета нет")
			}
			if sentOTP {
				t.Fatalf("testkit: Keycloak отклонил одноразовый код: %s", feedback(p.Body))
			}
			sentOTP = true
			p = b.PostForm(t, p.Resolve(formAction(t, p.Body)), url.Values{"otp": {b.nextTOTP(c.OTPSecret)}})
		default:
			t.Fatalf("testkit: неизвестная страница Keycloak: %s", feedback(p.Body))
		}
	}
	t.Fatalf("testkit: вход в Keycloak не завершился за 10 шагов")
	return Page{}
}

var (
	formActionRe     = regexp.MustCompile(`<form[^>]*action="([^"]+)"`)
	registrationLink = regexp.MustCompile(`href="([^"]*/login-actions/registration[^"]*)"`)
	feedbackRe       = regexp.MustCompile(`(?s)(?:kc-feedback-text|input-error[^"]*)"[^>]*>(.*?)<`)
	titleRe          = regexp.MustCompile(`(?s)<title>(.*?)</title>`)
)

func formAction(t testing.TB, body string) string {
	t.Helper()
	m := formActionRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("testkit: на странице Keycloak нет формы")
	}
	return html.UnescapeString(m[1])
}

// feedback — сообщение Keycloak пользователю (ошибка входа) либо
// заголовок страницы: для диагностики упавшего теста.
func feedback(body string) string {
	if m := feedbackRe.FindStringSubmatch(body); m != nil {
		return strings.TrimSpace(html.UnescapeString(m[1]))
	}
	if m := titleRe.FindStringSubmatch(body); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// nextTOTP — код для очередного входа. Keycloak не принимает повторно
// уже использованный код (защита от воспроизведения), а два входа теста
// часто укладываются в один 30-секундный шаг: берётся код следующего
// шага (окно политики OTP области — ±1 шаг), а если и он израсходован —
// тест ждёт.
func (b *Browser) nextTOTP(secret string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now().Unix() / totpPeriod
	step := now
	if last, ok := b.otpStep[secret]; ok && last >= step {
		step = last + 1
	}
	if wait := step - now - 1; wait > 0 {
		time.Sleep(time.Duration(wait*totpPeriod) * time.Second)
	}
	b.otpStep[secret] = step
	return totpAt(secret, step)
}

// totpPeriod — шаг TOTP в секундах (otpPolicyPeriod областей).
const totpPeriod = 30

// TOTP — одноразовый код RFC 6238 (HMAC-SHA1, 6 цифр, шаг 30 с) для
// момента at. Секрет — строка, как его хранит Keycloak (secretData
// учётных данных otp): приложение-аутентификатор получает её же в base32.
func TOTP(secret string, at time.Time) string { return totpAt(secret, at.Unix()/totpPeriod) }

func totpAt(secret string, step int64) string {
	mac := hmac.New(sha1.New, []byte(secret))
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step)) // #nosec G115 -- шаг времени неотрицателен
	mac.Write(msg[:])                                //nolint:errcheck // запись в hash.Hash не возвращает ошибку
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	code := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", code%1_000_000)
}

// Exchange обменивает код авторизации из перенаправления redirect на
// токены (конфиденциальный клиент с PKCE). Нужен тестам, которые проходят
// вход в Keycloak без BFF.
func (kc KeycloakServer) Exchange(t testing.TB, realm, clientID, secret string, redirect Page, redirectURI, verifier string) map[string]any {
	t.Helper()
	loc, err := url.Parse(redirect.Location())
	if err != nil {
		t.Fatalf("testkit: адрес возврата: %v", err)
	}
	code := loc.Query().Get("code")
	if code == "" {
		t.Fatalf("testkit: в адресе возврата нет кода: %s", redirect.Location())
	}
	return kc.Token(t, realm, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI},
		"client_id": {clientID}, "client_secret": {secret}, "code_verifier": {verifier},
	})
}

// AuthorizeURL — адрес запроса авторизации области realm с PKCE (S256).
// Дополнительные параметры (max_age, acr_values, prompt) — extra.
func (kc KeycloakServer) AuthorizeURL(realm, clientID, redirectURI, challenge string, extra url.Values) string {
	q := url.Values{
		"client_id": {clientID}, "response_type": {"code"}, "scope": {"openid"},
		"redirect_uri": {redirectURI}, "state": {"testkit"}, "nonce": {"testkit"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}
	for k, v := range extra {
		q[k] = v
	}
	return kc.Issuer(realm) + "/protocol/openid-connect/auth?" + q.Encode()
}

// PKCE — проверочный код и его хеш (RFC 7636, S256) для запроса
// авторизации теста.
func PKCE() (verifier, challenge string) {
	verifier = rand.Text() + rand.Text()
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}
