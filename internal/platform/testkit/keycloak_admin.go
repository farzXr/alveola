package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"testing"
	"time"
)

// KeycloakAdmin — административный API Keycloak от имени администратора
// области master: подготовка тестовых данных (учётные записи с паролем и
// одноразовым кодом, адреса возврата клиентов). Приложение этим API не
// пользуется — у него сервисная учётная запись alveola-admin с ролями
// manage-users и view-users (R0.4.1).
type KeycloakAdmin struct {
	kc KeycloakServer
}

// Admin возвращает административный API тестового Keycloak.
func (kc KeycloakServer) Admin() *KeycloakAdmin { return &KeycloakAdmin{kc: kc} }

// KeycloakUser — учётная запись, создаваемая тестом.
type KeycloakUser struct {
	// Email — адрес; он же имя пользователя.
	Email     string
	FirstName string
	LastName  string
	// Password — постоянный пароль; пусто — без пароля.
	Password string
	// EmailVerified — адрес подтверждён.
	EmailVerified bool
	// OTPSecret — секрет TOTP (строка, из байтов которой вычисляется код,
	// TOTP); пусто — второго фактора нет.
	OTPSecret string
	// RealmRoles — роли области (platform:support).
	RealmRoles []string
	// Attributes — атрибуты учётной записи (tenant_id).
	Attributes map[string][]string
}

// CreateUser создаёт учётную запись в области realm и возвращает её
// идентификатор (sub токенов). Действия, обязательные по умолчанию для
// новых учётных записей области (настройка OTP в alveola-platform),
// снимаются: второй фактор, если он нужен, задан OTPSecret.
func (a *KeycloakAdmin) CreateUser(t testing.TB, realm string, u KeycloakUser) string {
	t.Helper()
	first, last := u.FirstName, u.LastName
	if first == "" {
		first = "Тест"
	}
	if last == "" {
		last = "Пользователь"
	}
	var creds []map[string]any
	if u.Password != "" {
		creds = append(creds, map[string]any{"type": "password", "value": u.Password, "temporary": false})
	}
	if u.OTPSecret != "" {
		secret, err := json.Marshal(map[string]string{"value": u.OTPSecret})
		if err != nil {
			t.Fatalf("testkit: секрет OTP: %v", err)
		}
		// #nosec G101 -- секрет OTP задаёт тест; в коде — только параметры TOTP
		otp := map[string]any{
			"type":           "otp",
			"secretData":     string(secret),
			"credentialData": `{"subType":"totp","digits":6,"counter":0,"period":30,"algorithm":"HmacSHA1"}`,
		}
		creds = append(creds, otp)
	}
	body := map[string]any{
		"username": u.Email, "email": u.Email, "firstName": first, "lastName": last,
		"enabled": true, "emailVerified": u.EmailVerified, "credentials": creds,
		"attributes": u.Attributes,
	}
	reply := a.do(t, http.MethodPost, "/admin/realms/"+realm+"/users", body, http.StatusCreated)
	loc := reply.Header.Get("Location")
	id := path.Base(loc)
	if loc == "" || id == "" {
		t.Fatalf("testkit: Keycloak не вернул адрес созданной учётной записи")
	}
	// Действия по умолчанию (defaultAction области) назначаются при
	// создании — их снимает отдельный запрос. Представление отправляется
	// целиком: с декларативным профилем (Keycloak 24+) отсутствующие в
	// запросе атрибуты считаются удалёнными.
	rep := a.User(t, realm, id)
	rep["requiredActions"] = []string{}
	a.do(t, http.MethodPut, "/admin/realms/"+realm+"/users/"+id, rep, http.StatusNoContent)
	for _, role := range u.RealmRoles {
		var r map[string]any
		a.json(t, http.MethodGet, "/admin/realms/"+realm+"/roles/"+url.PathEscape(role), nil, &r)
		a.do(t, http.MethodPost, "/admin/realms/"+realm+"/users/"+id+"/role-mappings/realm", []map[string]any{r}, http.StatusNoContent)
	}
	return id
}

// User возвращает представление учётной записи id (поля UserRepresentation
// Keycloak).
func (a *KeycloakAdmin) User(t testing.TB, realm, id string) map[string]any {
	t.Helper()
	var rep map[string]any
	a.json(t, http.MethodGet, "/admin/realms/"+realm+"/users/"+id, nil, &rep)
	return rep
}

// RequireUserDeleted проверяет, что учётной записи id в области realm
// нет (404): её удалили (удаление данных организации, R1.5.3).
func (a *KeycloakAdmin) RequireUserDeleted(t testing.TB, realm, id string) {
	t.Helper()
	a.do(t, http.MethodGet, "/admin/realms/"+realm+"/users/"+id, nil, http.StatusNotFound)
}

// redirectMu упорядочивает изменение перечня адресов возврата клиента:
// параллельные тесты пакета иначе затирали бы адреса друг друга
// (чтение — изменение — запись).
var redirectMu sync.Mutex

// AllowRedirect добавляет адрес возврата uri клиенту clientID области
// realm. Адреса dev в файле области — localhost:5173 и localhost:8000, а
// тестовый сервер слушает случайный порт.
func (a *KeycloakAdmin) AllowRedirect(t testing.TB, realm, clientID, uri string) {
	t.Helper()
	redirectMu.Lock()
	defer redirectMu.Unlock()
	var clients []map[string]any
	a.json(t, http.MethodGet, "/admin/realms/"+realm+"/clients?clientId="+url.QueryEscape(clientID), nil, &clients)
	if len(clients) != 1 {
		t.Fatalf("testkit: клиент %s области %s не найден", clientID, realm)
	}
	c := clients[0]
	uris, _ := c["redirectUris"].([]any) //nolint:errcheck // отсутствие поля — пустой перечень
	uris = append(uris, uri)
	id, _ := c["id"].(string) //nolint:errcheck // поле id есть у каждого клиента
	a.do(t, http.MethodPut, "/admin/realms/"+realm+"/clients/"+id, map[string]any{"redirectUris": uris}, http.StatusNoContent)
}

// CreateClient создаёт клиента области realm по представлению rep
// (ClientRepresentation Keycloak) — например, клиента теста с прямой
// выдачей токена по паролю, которой у клиентов области нет (R0.4.6).
func (a *KeycloakAdmin) CreateClient(t testing.TB, realm string, rep map[string]any) {
	t.Helper()
	a.do(t, http.MethodPost, "/admin/realms/"+realm+"/clients", rep, http.StatusCreated)
}

// Token — токен области realm по форме form (client_credentials,
// authorization_code). Ответ — поля ответа конечной точки токенов.
func (kc KeycloakServer) Token(t testing.TB, realm string, form url.Values) map[string]any {
	t.Helper()
	var out map[string]any
	status, err := postForm(t.Context(), kc.Issuer(realm)+"/protocol/openid-connect/token", form, &out)
	if err != nil {
		t.Fatalf("testkit: токен области %s: %v", realm, err)
	}
	if status != http.StatusOK {
		t.Fatalf("testkit: токен области %s: %d %v", realm, status, out)
	}
	return out
}

func (a *KeycloakAdmin) adminToken(ctx context.Context) (string, error) {
	var out struct {
		AccessToken string `json:"access_token"`
	}
	status, err := postForm(ctx, a.kc.Issuer("master")+"/protocol/openid-connect/token", url.Values{
		"grant_type": {"password"}, "client_id": {"admin-cli"},
		"username": {a.kc.AdminUser}, "password": {a.kc.AdminPassword},
	}, &out)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK || out.AccessToken == "" {
		return "", fmt.Errorf("токен администратора: HTTP %d", status)
	}
	return out.AccessToken, nil
}

// do выполняет запрос административного API и сверяет код ответа.
func (a *KeycloakAdmin) do(t testing.TB, method, p string, body any, want int) KeycloakReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	token, err := a.adminToken(ctx)
	if err != nil {
		t.Fatalf("testkit: %v", err)
	}
	return KeycloakRequest(t, a.kc.BaseURL, token, method, p, body, want)
}

// Request — произвольный запрос административного API от имени
// администратора master с проверкой кода ответа (настройки провайдеров
// области в тестах федерации, R1.8.3).
func (a *KeycloakAdmin) Request(t testing.TB, method, p string, body any, want int) KeycloakReply {
	t.Helper()
	return a.do(t, method, p, body, want)
}

// KeycloakReply — ответ Keycloak с прочитанным телом.
type KeycloakReply struct {
	Status int
	Header http.Header
	Body   []byte
}

// Decode разбирает тело ответа как JSON.
func (r KeycloakReply) Decode(t testing.TB, out any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, out); err != nil {
		t.Fatalf("testkit: ответ Keycloak не разбирается: %v: %s", err, r.Body)
	}
}

// KeycloakRequest выполняет запрос p к Keycloak с токеном token и сверяет
// код ответа с want. Нужен тестам прав сервисной учётной записи: тот же
// запрос с её токеном обязан получить 403 там, где у неё нет роли.
func KeycloakRequest(t testing.TB, baseURL, token, method, p string, body any, want int) KeycloakReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("testkit: тело запроса: %v", err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+p, rd)
	if err != nil {
		t.Fatalf("testkit: запрос: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("testkit: %s %s: %v", method, p, err)
	}
	raw, err := io.ReadAll(resp.Body)
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		t.Fatalf("testkit: %s %s: ответ: %v", method, p, err)
	}
	if resp.StatusCode != want {
		t.Fatalf("testkit: %s %s: HTTP %d (ждали %d): %s", method, p, resp.StatusCode, want, raw)
	}
	return KeycloakReply{Status: resp.StatusCode, Header: resp.Header, Body: raw}
}

func (a *KeycloakAdmin) json(t testing.TB, method, p string, body, out any) {
	t.Helper()
	a.do(t, method, p, body, http.StatusOK).Decode(t, out)
}

func postForm(ctx context.Context, endpoint string, form url.Values, out any) (status int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	return resp.StatusCode, json.NewDecoder(resp.Body).Decode(out)
}
