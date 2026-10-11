package permify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"alveola/internal/platform/config"
)

// Entity — сущность схемы: тип и идентификатор.
type Entity struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Subject — субъект отношения: пользователь либо сущность (организация
// площадки, площадка устройства). Отношений-множеств (user set) схема не
// использует, поэтому Relation субъекта всегда пусто.
type Subject struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Relation string `json:"relation,omitempty"`
}

// Tuple — кортеж отношения «entity#relation@subject»:
// organization:T#admin@user:U.
type Tuple struct {
	Entity   Entity  `json:"entity"`
	Relation string  `json:"relation"`
	Subject  Subject `json:"subject"`
}

// String — запись кортежа в нотации Zanzibar, для журналов и сообщений.
func (t Tuple) String() string {
	return t.Entity.Type + ":" + t.Entity.ID + "#" + t.Relation + "@" + t.Subject.Type + ":" + t.Subject.ID
}

// ErrInvalidTuple — кортеж или фильтр не соответствует схеме: дефект
// записи, который движок отвергал бы всегда.
var ErrInvalidTuple = errors.New("permify: кортеж не соответствует схеме отношений")

// Validate проверяет кортеж по схеме: тип сущности, отношение, тип
// субъекта и непустые идентификаторы.
func (t Tuple) Validate() error {
	subjectType, ok := relations[t.Entity.Type][t.Relation]
	switch {
	case !ok:
		return fmt.Errorf("%w: нет отношения %s#%s", ErrInvalidTuple, t.Entity.Type, t.Relation)
	case t.Subject.Type != subjectType:
		return fmt.Errorf("%w: субъект %s#%s — %s, а не %s", ErrInvalidTuple, t.Entity.Type, t.Relation, subjectType, t.Subject.Type)
	case t.Entity.ID == "" || t.Subject.ID == "":
		return fmt.Errorf("%w: пустой идентификатор в %s", ErrInvalidTuple, t)
	case t.Subject.Relation != "":
		return fmt.Errorf("%w: отношения-множества схема не использует", ErrInvalidTuple)
	}
	return nil
}

// Filter — отбор кортежей для удаления и чтения. Пустое поле — «любое
// значение». Тип сущности обязателен всегда, а для удаления — ещё
// идентификаторы сущностей либо субъектов (Validate): фильтр без них
// удалил бы отношения всех организаций.
type Filter struct {
	EntityType  string   `json:"-"`
	EntityIDs   []string `json:"-"`
	Relation    string   `json:"-"`
	SubjectType string   `json:"-"`
	SubjectIDs  []string `json:"-"`
}

// Validate проверяет фильтр удаления по схеме.
func (f Filter) Validate() error {
	rels, ok := relations[f.EntityType]
	if !ok {
		return fmt.Errorf("%w: нет типа сущности %q", ErrInvalidTuple, f.EntityType)
	}
	if f.Relation != "" {
		subjectType, ok := rels[f.Relation]
		if !ok {
			return fmt.Errorf("%w: нет отношения %s#%s", ErrInvalidTuple, f.EntityType, f.Relation)
		}
		if f.SubjectType != "" && f.SubjectType != subjectType {
			return fmt.Errorf("%w: субъект %s#%s — %s, а не %s", ErrInvalidTuple, f.EntityType, f.Relation, subjectType, f.SubjectType)
		}
	}
	if len(f.SubjectIDs) > 0 && f.SubjectType == "" {
		return fmt.Errorf("%w: идентификаторы субъектов без типа", ErrInvalidTuple)
	}
	if len(f.EntityIDs) == 0 && len(f.SubjectIDs) == 0 {
		return fmt.Errorf("%w: фильтр удаления без идентификаторов сущностей и субъектов", ErrInvalidTuple)
	}
	for _, id := range append(append([]string{}, f.EntityIDs...), f.SubjectIDs...) {
		if id == "" {
			return fmt.Errorf("%w: пустой идентификатор в фильтре", ErrInvalidTuple)
		}
	}
	return nil
}

// tupleFilter — фильтр в теле запроса Permify.
type tupleFilter struct {
	Entity   filterEntity  `json:"entity"`
	Relation string        `json:"relation"`
	Subject  filterSubject `json:"subject"`
}

type filterEntity struct {
	Type string   `json:"type"`
	IDs  []string `json:"ids"`
}

type filterSubject struct {
	Type     string   `json:"type"`
	IDs      []string `json:"ids"`
	Relation string   `json:"relation"`
}

func (f Filter) body() tupleFilter {
	return tupleFilter{
		Entity:   filterEntity{Type: f.EntityType, IDs: nonNil(f.EntityIDs)},
		Relation: f.Relation,
		Subject:  filterSubject{Type: f.SubjectType, IDs: nonNil(f.SubjectIDs)},
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// APIError — ответ Permify с кодом не 2xx: HTTP-статус и код gRPC с
// сообщением из тела.
type APIError struct {
	Status  int
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("permify: %d: код %d: %s", e.Status, e.Code, e.Message)
}

// Client — HTTP API Permify одного арендатора.
type Client struct {
	base   string
	token  string
	tenant string
	http   *http.Client
}

// checkDepth — предел глубины обхода графа. Схема Alveola неглубокая
// (device → site → organization → роль: четыре шага), 20 — с запасом и
// на порядок меньше, чем потребовал бы цикл отношений.
const checkDepth = 20

// pageSize — размер страницы чтения кортежей и перечня сущностей.
const pageSize = 500

// New возвращает клиент по разделу permify конфигурации. hc nil —
// клиент со сроком обращения permify.timeout.
func New(c config.Permify, hc *http.Client) (*Client, error) {
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("permify: адрес %q: ожидается http(s)://host:port", c.URL)
	}
	if c.Tenant == "" {
		return nil, errors.New("permify: арендатор не задан")
	}
	if hc == nil {
		hc = &http.Client{Timeout: c.Timeout}
	}
	return &Client{base: strings.TrimSuffix(c.URL, "/"), token: c.Token.Reveal(), tenant: c.Tenant, http: hc}, nil
}

// Tenant — арендатор, с которым работает клиент.
func (c *Client) Tenant() string { return c.tenant }

// Health — GET /healthz: сервер принимает запросы.
func (c *Client) Health(ctx context.Context) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("permify: проверка состояния: %w", err)
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		return &APIError{Status: resp.StatusCode, Message: "healthz"}
	}
	return nil
}

// CreateTenant создаёт арендатора id. Нужен тестам (у каждого свой
// арендатор в общем контейнере) и окружениям с арендатором, отличным от
// t1; уже существующий арендатор — ошибка Permify.
func (c *Client) CreateTenant(ctx context.Context, id, name string) error {
	return c.post(ctx, "/v1/tenants/create", map[string]string{"id": id, "name": name}, nil)
}

// WriteSchema записывает схему и возвращает её версию. Каждая запись —
// новая версия, даже если текст не изменился; проверки без явной версии
// выполняются по последней.
func (c *Client) WriteSchema(ctx context.Context, schema string) (string, error) {
	var out struct {
		SchemaVersion string `json:"schema_version"`
	}
	err := c.post(ctx, c.path("/schemas/write"), map[string]string{"schema": schema}, &out)
	return out.SchemaVersion, err
}

// Write записывает кортежи и возвращает маркер снимка. Запись
// существующего кортежа ошибкой не является — повтор публикации
// идемпотентен.
func (c *Client) Write(ctx context.Context, tuples []Tuple) (string, error) {
	for _, t := range tuples {
		if err := t.Validate(); err != nil {
			return "", err
		}
	}
	var out struct {
		SnapToken string `json:"snap_token"`
	}
	err := c.post(ctx, c.path("/data/write"), map[string]any{
		"metadata": map[string]string{"schema_version": ""},
		"tuples":   tuples,
	}, &out)
	return out.SnapToken, err
}

// Delete удаляет кортежи по фильтру и возвращает маркер снимка. Удаление
// несуществующего ошибкой не является.
func (c *Client) Delete(ctx context.Context, f Filter) (string, error) {
	if err := f.Validate(); err != nil {
		return "", err
	}
	var out struct {
		SnapToken string `json:"snap_token"`
	}
	// attribute_filter обязателен в API Permify; пустой атрибутов не
	// затрагивает (атрибутов схема не использует).
	err := c.post(ctx, c.path("/data/delete"), map[string]any{
		"tuple_filter":     f.body(),
		"attribute_filter": map[string]any{},
	}, &out)
	return out.SnapToken, err
}

// Read возвращает все кортежи по фильтру (постранично, до конца).
// Фильтр чтения может не содержать идентификаторов: сверка читает все
// кортежи типа сущности.
func (c *Client) Read(ctx context.Context, f Filter) ([]Tuple, error) {
	if _, ok := relations[f.EntityType]; !ok {
		return nil, fmt.Errorf("%w: нет типа сущности %q", ErrInvalidTuple, f.EntityType)
	}
	var (
		all   []Tuple
		token string
	)
	for {
		var out struct {
			Tuples          []Tuple `json:"tuples"`
			ContinuousToken string  `json:"continuous_token"`
		}
		err := c.post(ctx, c.path("/data/relationships/read"), map[string]any{
			"metadata":         map[string]string{"snap_token": ""},
			"filter":           f.body(),
			"page_size":        pageSize,
			"continuous_token": token,
		}, &out)
		if err != nil {
			return nil, err
		}
		all = append(all, out.Tuples...)
		if out.ContinuousToken == "" || len(out.Tuples) == 0 {
			return all, nil
		}
		token = out.ContinuousToken
	}
}

// Check — право permission субъекта subject на сущность entity по
// последней версии схемы и последнему снимку отношений.
func (c *Client) Check(ctx context.Context, entity Entity, permission string, subject Subject) (bool, error) {
	var out struct {
		Can string `json:"can"`
	}
	err := c.post(ctx, c.path("/permissions/check"), map[string]any{
		"metadata":   map[string]any{"snap_token": "", "schema_version": "", "depth": checkDepth},
		"entity":     entity,
		"permission": permission,
		"subject":    subject,
	}, &out)
	if err != nil {
		return false, err
	}
	switch out.Can {
	case "CHECK_RESULT_ALLOWED":
		return true, nil
	case "CHECK_RESULT_DENIED":
		return false, nil
	default:
		// Неизвестный ответ — не «разрешено»: любая неопределённость
		// разрешается отказом (authorization-model.md, раздел 6).
		return false, fmt.Errorf("permify: неизвестный результат проверки %q", out.Can)
	}
}

// LookupEntity — идентификаторы сущностей типа entityType, на которые у
// субъекта есть право permission (все страницы).
func (c *Client) LookupEntity(ctx context.Context, entityType, permission string, subject Subject) ([]string, error) {
	var (
		ids   []string
		token string
	)
	for {
		var out struct {
			EntityIDs       []string `json:"entity_ids"`
			ContinuousToken string   `json:"continuous_token"`
		}
		err := c.post(ctx, c.path("/permissions/lookup-entity"), map[string]any{
			"metadata":         map[string]any{"snap_token": "", "schema_version": "", "depth": checkDepth},
			"entity_type":      entityType,
			"permission":       permission,
			"subject":          subject,
			"page_size":        pageSize,
			"continuous_token": token,
		}, &out)
		if err != nil {
			return nil, err
		}
		ids = append(ids, out.EntityIDs...)
		if out.ContinuousToken == "" || len(out.EntityIDs) == 0 {
			return ids, nil
		}
		token = out.ContinuousToken
	}
}

// LookupSubject — идентификаторы субъектов типа subjectType с правом
// permission на сущность entity (обратный запрос Permify
// /permissions/lookup-subject; R1.3.9): отбор получателей оповещения
// одним вызовом. Страницы перебираются до конца.
func (c *Client) LookupSubject(ctx context.Context, entity Entity, permission, subjectType string) ([]string, error) {
	var (
		ids   []string
		token string
	)
	for {
		var out struct {
			SubjectIDs      []string `json:"subject_ids"`
			ContinuousToken string   `json:"continuous_token"`
		}
		err := c.post(ctx, c.path("/permissions/lookup-subject"), map[string]any{
			"metadata":          map[string]any{"snap_token": "", "schema_version": "", "depth": checkDepth},
			"entity":            entity,
			"permission":        permission,
			"subject_reference": map[string]any{"type": subjectType, "relation": ""},
			"page_size":         pageSize,
			"continuous_token":  token,
		}, &out)
		if err != nil {
			return nil, err
		}
		ids = append(ids, out.SubjectIDs...)
		if out.ContinuousToken == "" || len(out.SubjectIDs) == 0 {
			return ids, nil
		}
		token = out.ContinuousToken
	}
}

// path — путь операции арендатора клиента.
func (c *Client) path(op string) string {
	return "/v1/tenants/" + url.PathEscape(c.tenant) + op
}

// post выполняет запрос с телом JSON и разбирает ответ в out (nil — тело
// ответа не нужно).
func (c *Client) post(ctx context.Context, path string, in, out any) (err error) {
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("permify: тело запроса %s: %w", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("permify: %s: %w", path, err)
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode/100 != 2 {
		apiErr := &APIError{Status: resp.StatusCode}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if rerr != nil || json.Unmarshal(raw, apiErr) != nil {
			apiErr.Message = strings.TrimSpace(string(raw))
		}
		return apiErr
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("permify: ответ %s: %w", path, err)
	}
	return nil
}
