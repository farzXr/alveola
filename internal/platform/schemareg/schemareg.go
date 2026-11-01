// Package schemareg — клиент реестра схем Apicurio Registry по API,
// совместимому с Confluent Schema Registry (ccompat v7, R2.2.3).
//
// API Confluent выбран, а не собственный API Apicurio v3: идентификатор
// схемы, который он выдаёт, — тот, что пишется в префикс тела формата
// Confluent и в заголовок schema_id (06-data-contracts.md, раздел 3.0), и
// его понимают сторонние инструменты разбора (Kafka UI, kcat).
//
// Шина (internal/platform/msgbus/kafka) только ищет идентификатор своей
// схемы и читает схемы записавших по идентификатору; регистрирует схемы
// задача миграций (alveola migrate schemas) до выката кода, и реестр
// отвергает несовместимую схему в режиме FULL_TRANSITIVE (06, раздел 6.1).
package schemareg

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
	"time"
)

// FullTransitive — режим совместимости реестра (06, раздел 6.1).
const FullTransitive = "FULL_TRANSITIVE"

// Ошибки реестра.
var (
	// ErrNotFound — схемы с таким содержимым под темой (или с таким
	// идентификатором) нет.
	ErrNotFound = errors.New("schemareg: схема не найдена")
	// ErrIncompatible — реестр отверг схему правилом совместимости.
	ErrIncompatible = errors.New("schemareg: схема несовместима")
)

// Error — отказ реестра с кодом ответа: 5xx и сбой соединения временны
// (повтор), 4xx — нет.
type Error struct {
	Status  int
	Code    int
	Message string
	err     error
}

func (e *Error) Error() string {
	return fmt.Sprintf("schemareg: HTTP %d (код %d): %s", e.Status, e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.err }

// Temporary — повтор имеет смысл: реестр недоступен или отвечает 5xx.
func Temporary(err error) bool {
	var e *Error
	if errors.As(err, &e) {
		return e.Status >= 500 || e.Status == http.StatusTooManyRequests
	}
	return err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrIncompatible)
}

// Client — клиент реестра.
type Client struct {
	base *url.URL
	http *http.Client
}

// New — клиент реестра по адресу baseURL (например,
// http://alveola-schema-registry.telemetry.svc:8080); путь API ccompat
// добавляется сам. hc = nil — клиент с таймаутом 10 с.
func New(baseURL string, hc *http.Client) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("schemareg: адрес реестра %q: нужен http(s)://хост[:порт]", baseURL)
	}
	u.Path += "/apis/ccompat/v7"
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{base: u, http: hc}, nil
}

type schemaBody struct {
	Schema     string `json:"schema"`
	SchemaType string `json:"schemaType,omitempty"`
}

type idBody struct {
	ID int32 `json:"id"`
}

// Lookup — идентификатор схемы text под темой subject без регистрации
// (POST /subjects/{subject}); ErrNotFound — такой схемы под темой нет.
func (c *Client) Lookup(ctx context.Context, subject, text string) (int32, error) {
	var out idBody
	if err := c.do(ctx, http.MethodPost, "/subjects/"+url.PathEscape(subject), schemaBody{Schema: text}, &out); err != nil {
		return 0, fmt.Errorf("schemareg: поиск схемы темы %s: %w", subject, err)
	}
	return out.ID, nil
}

// Register регистрирует схему text под темой subject (POST
// /subjects/{subject}/versions) и возвращает её идентификатор; повтор с
// той же схемой новой версии не создаёт. ErrIncompatible — реестр отверг
// схему правилом совместимости (текст отказа — в ошибке).
func (c *Client) Register(ctx context.Context, subject, text string) (int32, error) {
	var out idBody
	if err := c.do(ctx, http.MethodPost, "/subjects/"+url.PathEscape(subject)+"/versions", schemaBody{Schema: text}, &out); err != nil {
		return 0, fmt.Errorf("schemareg: регистрация схемы темы %s: %w", subject, err)
	}
	return out.ID, nil
}

// SchemaByID — текст схемы по идентификатору (GET /schemas/ids/{id}).
func (c *Client) SchemaByID(ctx context.Context, id int32) (string, error) {
	var out schemaBody
	if err := c.do(ctx, http.MethodGet, "/schemas/ids/"+strconv.FormatInt(int64(id), 10), nil, &out); err != nil {
		return "", fmt.Errorf("schemareg: схема %d: %w", id, err)
	}
	return out.Schema, nil
}

// Compatibility — глобальный режим совместимости реестра (GET /config).
func (c *Client) Compatibility(ctx context.Context) (string, error) {
	var out struct {
		CompatibilityLevel string `json:"compatibilityLevel"`
	}
	if err := c.do(ctx, http.MethodGet, "/config", nil, &out); err != nil {
		return "", fmt.Errorf("schemareg: режим совместимости: %w", err)
	}
	return out.CompatibilityLevel, nil
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	u := *c.base
	u.Path += path
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.schemaregistry.v1+json, application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/vnd.schemaregistry.v1+json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // тело прочитано ниже, ошибка закрытия ничего не меняет
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Code    int    `json:"error_code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e) //nolint:errcheck // тело отказа может быть не JSON: тогда в ошибке только статус
		re := &Error{Status: resp.StatusCode, Code: e.Code, Message: e.Message}
		switch resp.StatusCode {
		case http.StatusNotFound:
			re.err = ErrNotFound
		case http.StatusConflict:
			re.err = ErrIncompatible
		}
		return re
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("ответ реестра не разобран: %w", err)
	}
	return nil
}
