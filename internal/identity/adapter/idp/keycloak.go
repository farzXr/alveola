// Package idp — административный API Keycloak (C4 L4
// 10g/04-idp-admin-client.puml, KeycloakAdmin): операции, которые
// инициирует платформа и исполняет провайдер.
//
// Сервисная учётная запись — клиент alveola-admin управляемой области с
// ролями manage-users и view-users (deploy/keycloak, R0.4.1), не
// realm-admin: realm-admin позволил бы ослабить политику паролей и потоки
// входа — то, за что отвечает провайдер (NFR-SEC-4).
package idp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"alveola/internal/identity/app/offboarding"
	"alveola/internal/identity/app/onboarding"
	"alveola/internal/identity/app/recovery"
	"alveola/internal/identity/domain"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
)

// KeycloakAdmin — административный API одной области.
type KeycloakAdmin struct {
	base     string
	realm    string
	clientID string
	secret   config.Secret
	http     *http.Client

	mu    sync.Mutex
	token config.Secret
	exp   time.Time
}

var (
	_ onboarding.Provisioner  = (*KeycloakAdmin)(nil)
	_ offboarding.Provisioner = (*KeycloakAdmin)(nil)
	_ recovery.Provisioner    = (*KeycloakAdmin)(nil)
)

// New возвращает клиента по разделу конфигурации keycloak_admin.
func New(cfg config.KeycloakAdmin, httpClient *http.Client) (*KeycloakAdmin, error) {
	if cfg.ClientSecret.Reveal() == "" {
		return nil, errors.New("keycloak_admin.client_secret: обязательное значение")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &KeycloakAdmin{
		base: strings.TrimSuffix(cfg.BaseURL, "/"), realm: cfg.Realm,
		clientID: cfg.ClientID, secret: cfg.ClientSecret, http: httpClient,
	}, nil
}

// refreshBefore — токен обновляется заранее, при остатке меньше 30 с: по
// факту отказа первый вызов после истечения получал бы 401 и
// повторялся (10g/04, tokenCache).
const refreshBefore = 30 * time.Second

// accessToken — токен сервисной учётной записи из кэша либо новый
// (client_credentials). Без кэша каждая операция — два обращения к
// провайдеру вместо одного.
func (k *KeycloakAdmin) accessToken(ctx context.Context) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.token != "" && time.Now().Add(refreshBefore).Before(k.exp) {
		return k.token.Reveal(), nil
	}
	form := url.Values{
		"grant_type": {"client_credentials"}, "client_id": {k.clientID}, "client_secret": {k.secret.Reveal()},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		k.base+"/realms/"+url.PathEscape(k.realm)+"/protocol/openid-connect/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := k.send(req, http.StatusOK, &out); err != nil {
		return "", fmt.Errorf("idp: токен сервисной учётной записи: %w", err)
	}
	k.token = config.Secret(out.AccessToken)
	k.exp = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	return out.AccessToken, nil
}

// user — UserRepresentation в объёме, который читает платформа.
type user struct {
	ID            string              `json:"id"`
	Email         string              `json:"email"`
	EmailVerified bool                `json:"emailVerified"`
	Enabled       bool                `json:"enabled"`
	Attributes    map[string][]string `json:"attributes"`
}

// GetUser — onboarding.Provisioner.
func (k *KeycloakAdmin) GetUser(ctx context.Context, id string) (domain.Account, error) {
	var u user
	if err := k.call(ctx, http.MethodGet, "/users/"+url.PathEscape(id), nil, http.StatusOK, &u); err != nil {
		return domain.Account{}, err
	}
	return account(u), nil
}

// SetAttribute — onboarding.Provisioner. Представление учётной записи
// отправляется целиком: с декларативным профилем (Keycloak 24+)
// атрибуты, отсутствующие в запросе изменения, считаются удалёнными.
func (k *KeycloakAdmin) SetAttribute(ctx context.Context, id, name, value string) error {
	var rep map[string]any
	if err := k.call(ctx, http.MethodGet, "/users/"+url.PathEscape(id), nil, http.StatusOK, &rep); err != nil {
		return err
	}
	attrs, _ := rep["attributes"].(map[string]any) //nolint:errcheck // нет атрибутов — пустой набор
	if attrs == nil {
		attrs = map[string]any{}
	}
	attrs[name] = []string{value}
	rep["attributes"] = attrs
	return k.call(ctx, http.MethodPut, "/users/"+url.PathEscape(id), rep, http.StatusNoContent, nil)
}

// SendVerifyEmail — onboarding.Provisioner.
func (k *KeycloakAdmin) SendVerifyEmail(ctx context.Context, id, clientID, redirectURI string) error {
	q := url.Values{"client_id": {clientID}, "redirect_uri": {redirectURI}}
	return k.call(ctx, http.MethodPut, "/users/"+url.PathEscape(id)+"/send-verify-email?"+q.Encode(), nil, http.StatusNoContent, nil)
}

// FindByEmail — recovery.Provisioner: поиск по точному совпадению адреса
// (exact=true; без него Keycloak ищет подстроку).
func (k *KeycloakAdmin) FindByEmail(ctx context.Context, email string) (domain.Account, error) {
	q := url.Values{"email": {email}, "exact": {"true"}, "max": {"2"}}
	var users []user
	if err := k.call(ctx, http.MethodGet, "/users?"+q.Encode(), nil, http.StatusOK, &users); err != nil {
		return domain.Account{}, err
	}
	if len(users) != 1 {
		// Адреса в области уникальны (duplicateEmailsAllowed = false):
		// не одна запись — значит, нет ни одной.
		return domain.Account{}, domain.ErrAccountNotFound
	}
	return account(users[0]), nil
}

// ExecuteActionsEmail — recovery.Provisioner: письмо Keycloak со ссылкой
// на обязательные действия (UPDATE_PASSWORD).
func (k *KeycloakAdmin) ExecuteActionsEmail(ctx context.Context, id string, actions []string, lifespan time.Duration,
	clientID, redirectURI string) error {
	q := url.Values{
		"lifespan":     {strconv.Itoa(int(lifespan / time.Second))},
		"client_id":    {clientID},
		"redirect_uri": {redirectURI},
	}
	return k.call(ctx, http.MethodPut, "/users/"+url.PathEscape(id)+"/execute-actions-email?"+q.Encode(), actions, http.StatusNoContent, nil)
}

// DisableUser — offboarding.Provisioner: учётная запись отключается
// (enabled = false), её сессии у провайдера завершаются (logout), и
// обновить токен исключённый уже не может. Представление учётной записи
// отправляется целиком, как в SetAttribute: с декларативным профилем
// отсутствующие в запросе атрибуты считаются удалёнными. Уже отключённая
// — без изменения представления, сессии завершаются повторно (успех).
func (k *KeycloakAdmin) DisableUser(ctx context.Context, id string) error {
	path := "/users/" + url.PathEscape(id)
	var rep map[string]any
	if err := k.call(ctx, http.MethodGet, path, nil, http.StatusOK, &rep); err != nil {
		return err
	}
	if enabled, _ := rep["enabled"].(bool); enabled { //nolint:errcheck // нет поля — учётная запись не включена
		rep["enabled"] = false
		if err := k.call(ctx, http.MethodPut, path, rep, http.StatusNoContent, nil); err != nil {
			return err
		}
	}
	return k.call(ctx, http.MethodPost, path+"/logout", nil, http.StatusNoContent, nil)
}

// FindByTenant — erasure.Accounts: учётные записи с атрибутом tenant_id
// организации (поиск по атрибуту q=tenant_id:<id>, точное совпадение),
// постранично.
func (k *KeycloakAdmin) FindByTenant(ctx context.Context, tenantID uuid.UUID) ([]domain.Account, error) {
	const page = 100
	var out []domain.Account
	for first := 0; ; first += page {
		q := url.Values{"q": {onboarding.AttributeTenantID + ":" + tenantID.String()}, "exact": {"true"},
			"first": {strconv.Itoa(first)}, "max": {strconv.Itoa(page)}, "briefRepresentation": {"false"}}
		var users []user
		if err := k.call(ctx, http.MethodGet, "/users?"+q.Encode(), nil, http.StatusOK, &users); err != nil {
			return nil, err
		}
		for _, u := range users {
			if a := account(u); a.TenantID == tenantID {
				out = append(out, a)
			}
		}
		if len(users) < page {
			return out, nil
		}
	}
}

// DeleteUser — erasure.Accounts: учётная запись удаляется вместе с её
// сессиями у провайдера; её уже нет — успех (шаг саги повторяется).
func (k *KeycloakAdmin) DeleteUser(ctx context.Context, id string) error {
	err := k.call(ctx, http.MethodDelete, "/users/"+url.PathEscape(id), nil, http.StatusNoContent, nil)
	if errors.Is(err, domain.ErrAccountNotFound) {
		return nil
	}
	return err
}

func account(u user) domain.Account {
	a := domain.Account{ID: u.ID, Email: u.Email, EmailVerified: u.EmailVerified, Enabled: u.Enabled}
	if v := u.Attributes[onboarding.AttributeTenantID]; len(v) > 0 {
		if id, err := uuid.Parse(v[0]); err == nil {
			a.TenantID = id
		}
	}
	return a
}

// call выполняет запрос административного API области: path — от
// /admin/realms/<область>.
func (k *KeycloakAdmin) call(ctx context.Context, method, path string, body any, want int, out any) error {
	token, err := k.accessToken(ctx)
	if err != nil {
		return err
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, k.base+"/admin/realms/"+url.PathEscape(k.realm)+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return k.send(req, want, out)
}

// send выполняет запрос и разбирает ответ. 404 — domain.ErrAccountNotFound;
// сеть и 5xx — apperr.Unavailable (повтор с отсрочкой у потребителя
// событий); прочие коды — ошибка запроса.
func (k *KeycloakAdmin) send(req *http.Request, want int, out any) error {
	resp, err := k.http.Do(req)
	if err != nil {
		return apperr.Wrap(apperr.Unavailable, fmt.Errorf("idp: %s %s: %w", req.Method, req.URL.Path, err))
	}
	defer resp.Body.Close() //nolint:errcheck // ошибка закрытия тела ответа значения не имеет
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return apperr.Wrap(apperr.Unavailable, fmt.Errorf("idp: ответ %s: %w", req.URL.Path, err))
	}
	switch {
	case resp.StatusCode == want:
	case resp.StatusCode == http.StatusNotFound:
		return domain.ErrAccountNotFound
	case resp.StatusCode >= http.StatusInternalServerError:
		return apperr.Wrap(apperr.Unavailable, fmt.Errorf("idp: %s %s: HTTP %d", req.Method, req.URL.Path, resp.StatusCode))
	default:
		return fmt.Errorf("idp: %s %s: HTTP %d: %s", req.Method, req.URL.Path, resp.StatusCode, raw)
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("idp: ответ %s не разбирается: %w", req.URL.Path, err)
	}
	return nil
}
