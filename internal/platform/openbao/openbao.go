// Package openbao — клиент HTTP API OpenBao (13a-technology-stack.md,
// раздел 11.4; R2.1.4): вход по учётной записи Kubernetes и хранилище kv
// версии 2. Приложение обращается к OpenBao само только за ключами
// организаций (crypto/baokeys); прочие секреты доставляет External
// Secrets Operator.
//
// Клиент — на net/http, а не на модуле api OpenBao: из API нужны пять
// запросов, а модуль тянет за собой десятки зависимостей (HCL, плагины,
// старые библиотеки Vault) в образ приложения и в make vuln.
package openbao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"alveola/internal/platform/config"
)

// Ошибки ответов.
var (
	// ErrNotFound — пути нет (404).
	ErrNotFound = errors.New("openbao: не найдено")
	// ErrCASMismatch — запись с check-and-set отвергнута: версия секрета
	// уже другая (для cas = 0 — секрет уже существует).
	ErrCASMismatch = errors.New("openbao: секрет уже изменён (check-and-set)")
)

// renewBefore — запас до истечения токена: токен, которому осталось
// меньше, заменяется новым входом до запроса, а не после отказа.
const renewBefore = 30 * time.Second

// Client — клиент одного сервера OpenBao. Безопасен для конкурентного
// использования.
type Client struct {
	base    *url.URL
	http    *http.Client
	cfg     config.OpenBao
	mu      sync.Mutex
	token   string
	expires time.Time // нулевое — токен без срока (готовый токен dev)
}

// New — клиент по разделу openbao конфигурации.
func New(cfg config.OpenBao) (*Client, error) {
	base, err := url.Parse(strings.TrimRight(cfg.Addr, "/"))
	if err != nil || base.Host == "" {
		return nil, fmt.Errorf("openbao.addr: %q — не адрес", cfg.Addr)
	}
	c := &Client{base: base, http: &http.Client{Timeout: cfg.Timeout}, cfg: cfg}
	if t := cfg.Token.Reveal(); t != "" {
		c.token = t
	}
	return c, nil
}

// response — тело ответа API: data — полезная нагрузка, errors — причины
// отказа.
type response struct {
	Data   json.RawMessage `json:"data"`
	Errors []string        `json:"errors"`
	Auth   *struct {
		ClientToken   string `json:"client_token"`
		LeaseDuration int    `json:"lease_duration"`
	} `json:"auth"`
}

// Do выполняет запрос method к /v1/path с телом body (nil — без тела) и
// разбирает поле data ответа в out (nil — не разбирать). 404 —
// ErrNotFound. Токен, отвергнутый сервером (403), заменяется новым входом
// и запрос повторяется один раз: роль могли перевыпустить, а токен —
// отозвать раньше срока.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	err := c.do(ctx, method, path, body, out)
	if errors.Is(err, errForbidden) && c.cfg.Token.Reveal() == "" {
		c.mu.Lock()
		c.token = ""
		c.mu.Unlock()
		err = c.do(ctx, method, path, body, out)
	}
	return err
}

// errForbidden — 403 от сервера: токен недействителен либо политика
// запрещает путь.
var errForbidden = errors.New("openbao: доступ запрещён")

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	token, err := c.currentToken(ctx)
	if err != nil {
		return err
	}
	resp, status, err := c.send(ctx, method, path, token, body)
	if err != nil {
		return err
	}
	switch {
	case status == http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNotFound, path)
	case status == http.StatusForbidden:
		return fmt.Errorf("%w: %s %s: %s", errForbidden, method, path, strings.Join(resp.Errors, "; "))
	case status == http.StatusBadRequest && casMismatch(resp.Errors):
		return fmt.Errorf("%w: %s", ErrCASMismatch, path)
	case status >= 300:
		return fmt.Errorf("openbao: %s %s: %d %s", method, path, status, strings.Join(resp.Errors, "; "))
	}
	if out != nil && len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, out); err != nil {
			return fmt.Errorf("openbao: %s %s: разбор ответа: %w", method, path, err)
		}
	}
	return nil
}

// casMismatch — причина отказа записи kv версии 2 с check-and-set.
func casMismatch(errs []string) bool {
	for _, e := range errs {
		if strings.Contains(e, "check-and-set") {
			return true
		}
	}
	return false
}

func (c *Client) send(ctx context.Context, method, path, token string, body any) (response, int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return response{}, 0, err
		}
		rd = bytes.NewReader(b)
	}
	u := c.base.JoinPath("v1", path)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return response{}, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return response{}, 0, fmt.Errorf("openbao: %s %s: %w", method, path, err)
	}
	defer res.Body.Close() //nolint:errcheck // тело прочитано
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return response{}, 0, fmt.Errorf("openbao: %s %s: %w", method, path, err)
	}
	var r response
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &r); err != nil {
			return response{}, 0, fmt.Errorf("openbao: %s %s: ответ %d не JSON", method, path, res.StatusCode)
		}
	}
	return r, res.StatusCode, nil
}

// currentToken — действующий токен: готовый токен конфигурации либо
// полученный входом по учётной записи пода; истекающий заменяется.
func (c *Client) currentToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && (c.expires.IsZero() || time.Until(c.expires) > renewBefore) {
		return c.token, nil
	}
	if t := c.cfg.Token.Reveal(); t != "" {
		c.token = t
		return t, nil
	}
	jwt, err := os.ReadFile(c.cfg.JWTPath)
	if err != nil {
		return "", fmt.Errorf("openbao: токен учётной записи пода: %w", err)
	}
	resp, status, err := c.send(ctx, http.MethodPost, "auth/"+c.cfg.AuthMount+"/login", "",
		map[string]string{"role": c.cfg.Role, "jwt": strings.TrimSpace(string(jwt))})
	if err != nil {
		return "", err
	}
	if status != http.StatusOK || resp.Auth == nil || resp.Auth.ClientToken == "" {
		return "", fmt.Errorf("openbao: вход роли %s: %d %s", c.cfg.Role, status, strings.Join(resp.Errors, "; "))
	}
	c.token = resp.Auth.ClientToken
	c.expires = time.Time{}
	if resp.Auth.LeaseDuration > 0 {
		c.expires = time.Now().Add(time.Duration(resp.Auth.LeaseDuration) * time.Second)
	}
	return c.token, nil
}

// KV — хранилище kv версии 2 по пути монтирования mount.
type KV struct {
	c     *Client
	mount string
}

// KV — хранилище kv версии 2.
func (c *Client) KV(mount string) *KV { return &KV{c: c, mount: mount} }

// Create записывает секрет path, только если его ещё нет (check-and-set
// = 0): существующий — ErrCASMismatch.
//
// Запись поверх существующего секрета для kv версии 2 — операция update, и
// политика только с create (записанная версия неизменна и для токена
// приложения, deploy/staging/install.sh) отвечает 403 раньше проверки
// check-and-set. Поэтому отказ сверяется чтением: секрет есть —
// ErrCASMismatch, нет — исходный отказ.
func (k *KV) Create(ctx context.Context, path string, data map[string]string) error {
	err := k.c.Do(ctx, http.MethodPost, k.mount+"/data/"+path,
		map[string]any{"options": map[string]int{"cas": 0}, "data": data}, nil)
	if !errors.Is(err, errForbidden) {
		return err
	}
	if _, getErr := k.Get(ctx, path); getErr == nil {
		return fmt.Errorf("%w: %s", ErrCASMismatch, path)
	}
	return err
}

// Get читает действующую версию секрета path; нет — ErrNotFound.
func (k *KV) Get(ctx context.Context, path string) (map[string]string, error) {
	var out struct {
		Data map[string]string `json:"data"`
	}
	if err := k.c.Do(ctx, http.MethodGet, k.mount+"/data/"+path, nil, &out); err != nil {
		return nil, err
	}
	if out.Data == nil {
		// Версия удалена (delete без destroy): API отвечает 404 с
		// метаданными, но на случай иной версии сервера — то же.
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	return out.Data, nil
}

// List — имена под префиксом prefix (без завершающей /); нет ни одного
// — пустой перечень.
func (k *KV) List(ctx context.Context, prefix string) ([]string, error) {
	var out struct {
		Keys []string `json:"keys"`
	}
	err := k.c.Do(ctx, "LIST", k.mount+"/metadata/"+prefix+"/", nil, &out)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return out.Keys, err
}

// Destroy безвозвратно удаляет секрет path со всеми версиями и
// метаданными; нет — не ошибка.
func (k *KV) Destroy(ctx context.Context, path string) error {
	err := k.c.Do(ctx, http.MethodDelete, k.mount+"/metadata/"+path, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}
