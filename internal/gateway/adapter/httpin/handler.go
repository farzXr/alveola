package httpin

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"alveola/api"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/httpx"
)

// BaseURL — префикс клиентского API (servers в alveola-api.yaml;
// 00-conventions.md, раздел 14).
const BaseURL = "/api/v1"

// Options — обёртки и собственные обработчики маршрутов (Register).
type Options struct {
	// Auth — аутентификация операций с security контракта: токен в
	// заголовке либо сессия BFF (session.Middleware, R0.4.2).
	Auth httpx.Middleware
	// Tenant — контекст организации (tenantctx.Binder.Middleware) после
	// аутентификации; действует на маршруты с {orgId}. nil — без него.
	Tenant httpx.Middleware
	// RateLimit — ограничение частоты (ratelimit.Limiter.Middleware,
	// R1.3.11): после контекста организации и до решения о доступе и
	// идемпотентности (13a, раздел 11.3); класс операции —
	// по шаблону маршрута (RateClass). Действует и на операции из Public.
	// nil — без него.
	RateLimit httpx.Middleware
	// Idempotency — ключ Idempotency-Key изменяющих операций
	// (idem.Guard.Middleware, R0.4.3) — последняя из проверок перед
	// обработчиком (10a, порядок обработки). nil — без неё.
	Idempotency httpx.Middleware
	// Public — обработчики операций без аутентификации (security: []):
	// шаблон маршрута («GET /api/v1/auth/login») → обработчик. Регистрируются
	// вместо порождённых и без Auth.
	Public map[string]http.Handler
	// Custom — обработчики операций с аутентификацией, которым строгий
	// ответ не подходит (кука в ответе: выход BFF). Регистрируются вместо
	// порождённых, обёрнутые в Auth.
	Custom map[string]http.Handler
	// StepUp — подтверждение второго фактора для операций с
	// необратимыми последствиями (FR-2a; authn.RequireStepUp): шаблон
	// маршрута → проверка, после Auth. Нарушение — 401 с параметрами
	// повторной аутентификации, а не отказ (R0.4.6).
	StepUp map[string]httpx.Middleware
	// Include — какие операции регистрировать на этом слушателе; nil —
	// все. Клиентский слушатель консоль поддержки не обслуживает, а
	// слушатель консоли — ничего, кроме неё (отдельный периметр, T-71;
	// IsSupport).
	Include func(pattern string) bool
}

// IsSupport — операция консоли поддержки (/support/**): сервер admin
// контракта обслуживает только их.
func IsSupport(pattern string) bool { return strings.Contains(pattern, " "+BaseURL+"/support/") }

// IsConsole — маршрут слушателя консоли поддержки: операции /support/**
// и вход, возврат и выход BFF (startLogin, completeLogin, logout) — у
// консоли свой вход сотрудника через BFF (R1.4.1) на её слушателе, с
// теми же путями, что у веб-клиента, но другой областью Keycloak и
// другой кукой.
func IsConsole(pattern string) bool {
	switch pattern {
	case http.MethodGet + " " + BaseURL + "/auth/login", http.MethodGet + " " + BaseURL + "/auth/callback",
		http.MethodPost + " " + BaseURL + "/auth/logout":
		return true
	}
	return IsSupport(pattern)
}

// IsDevice — операция сервера device контракта (bootstrapDevice,
// rotateDeviceCertificate, R1.1.2–R1.1.6; обновление прошивки
// /devices/firmware/**, R1.2.1): её обслуживает точка входа устройств с
// взаимной аутентификацией, а клиентский слушатель — нет (servers
// alveola-api.yaml; решение Р-9). Все пути сервера device начинаются с
// /devices/, а пути клиентского API к устройствам — с
// /organizations/{orgId}/devices.
func IsDevice(pattern string) bool {
	return strings.Contains(pattern, " "+BaseURL+"/devices/")
}

// Register регистрирует маршруты всех операций контракта на mux.
//
// Маршруты ложатся прямо в mux слушателя, а не во вложенный: httpx.Trace
// берёт шаблон маршрута у mux слушателя (r.Pattern), и спан получает имя
// «GET /api/v1/organizations/{orgId}/telemetry/latest», а не префикса.
//
// Auth оборачивает обработчик каждой операции ДО разбора параметров:
// генератор применяет собственные Middlewares уже после разбора, и
// запрос без токена с неверным параметром получал бы 422 вместо 401 —
// неаутентифицированный клиент узнавал бы правила валидации. Поэтому
// обёртка ставится при регистрации (authMux). Операции входа BFF и
// восстановления доступа (security: [] контракта) аутентификации не
// требуют и регистрируются из Options.Public без неё (R0.4.2).
//
// Ошибки — единственным ProblemWriter (00-conventions.md, раздел 8):
// неразбираемый параметр или тело — apperr.BadRequest (400 bad-request:
// «синтаксически некорректен», ответ BadRequest контракта), кроме
// отсутствующего If-Match — apperr.PreconditionRequired (428,
// 05-api-contracts-overview.md, раздел 2.10; R1.3.5); ошибка обработчика —
// по её виду; нереализованная операция — NotFound с предупреждением в
// журнале.
func Register(mux *http.ServeMux, si api.StrictServerInterface, pw httpx.ProblemWriter, logger *slog.Logger, opts Options) {
	strict := api.NewStrictHandlerWithOptions(si, nil, api.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			pw.Write(w, r, apperr.Wrap(apperr.BadRequest, err))
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			var ni *NotImplementedError
			if errors.As(err, &ni) {
				logger.WarnContext(r.Context(), "запрошена нереализованная операция", "operation", ni.Operation)
			}
			pw.Write(w, r, err)
		},
	})
	api.HandlerWithOptions(strict, api.StdHTTPServerOptions{
		BaseURL:    BaseURL,
		BaseRouter: authMux{mux: mux, opts: opts, pw: pw},
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			pw.Write(w, r, paramError(err))
		},
	})
	for path, allow := range shadowedPaths {
		if opts.Include != nil && !opts.Include(http.MethodGet+" "+path) {
			continue
		}
		for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
			mux.Handle(m+" "+path, methodNotAllowed(allow))
		}
	}
}

// shadowedPaths — пути контракта, совпадающие с шаблоном соседней
// операции: GET …/devices/status (getDevicesStatus, R0.5.5) совпадает с
// …/devices/{deviceId}, у которого объявлены PATCH и DELETE. Без явных
// маршрутов PATCH …/devices/status попал бы в updateDevice с deviceId
// «status», а ответ 405 на OPTIONS перечислял бы в Allow чужие методы.
// Значение — методы пути по контракту.
var shadowedPaths = map[string]string{
	BaseURL + "/organizations/{orgId}/devices/status": "GET, HEAD",
}

// methodNotAllowed — 405 с перечнем методов пути (RFC 9110, 15.5.6).
func methodNotAllowed(allow string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", allow)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	})
}

// authMux — api.ServeMux, который регистрирует каждый маршрут в mux
// слушателя обёрнутым в Auth (и Tenant), а маршруты из Options.Public и
// Options.Custom — их обработчиками вместо порождённых.
type authMux struct {
	mux  *http.ServeMux
	opts Options
	pw   httpx.ProblemWriter
}

func (m authMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	if m.opts.Include != nil && !m.opts.Include(pattern) {
		return
	}
	if public, ok := m.opts.Public[pattern]; ok {
		h := dropEmptyQuery(public, m.pw)
		if m.opts.RateLimit != nil {
			h = m.opts.RateLimit(h)
		}
		m.mux.Handle(pattern, h)
		return
	}
	var next http.Handler = http.HandlerFunc(h)
	if custom, ok := m.opts.Custom[pattern]; ok {
		next = custom
	}
	next = dropEmptyQuery(next, m.pw)
	if m.opts.Idempotency != nil {
		next = m.opts.Idempotency(next)
	}
	if m.opts.RateLimit != nil {
		next = m.opts.RateLimit(next)
	}
	if m.opts.Tenant != nil {
		next = m.opts.Tenant(next)
	}
	if stepUp, ok := m.opts.StepUp[pattern]; ok {
		next = stepUp(next)
	}
	m.mux.Handle(pattern, m.opts.Auth(next))
}

// arrayQuery — параметры запроса контракта, объявленные массивом в стиле
// form (explode: false): siteIds, deviceIds и перечни состояний.
var arrayQuery = map[string]bool{"deviceIds": true, "siteIds": true, "status": true, "state": true}

// timeQuery — параметры запроса контракта с форматом date-time.
var timeQuery = map[string]bool{"from": true, "to": true}

// errEmptyTime — пустое значение параметра date-time.
var errEmptyTime = errors.New("httpin: пустое значение параметра даты и времени")

// dropEmptyQuery убирает из запроса параметры-массивы с пустым значением
// («?deviceIds=»): для массива в стиле form пустое значение — массив без
// элементов, то есть «фильтра нет» (контракт прямо говорит это о
// siteIds), а разборщик oapi-codegen пытался бы разобрать пустую строку
// как UUID и отвечал бы 400 на допустимый по схеме запрос (найдено
// Schemathesis, R0.3.7).
//
// Пустое значение скалярного параметра остаётся как есть (R0.4.7):
// allowEmptyValue в контракте не задан, и для числа или логического
// значения пустая строка — неверный тип, то есть 400 разборщика
// (Schemathesis, негативный проход: «limit=» обязан отвергаться); для
// строки пустое значение допустимо схемой и обработчик трактует его как
// отсутствие (cursor, returnTo).
//
// Пустое значение параметра с форматом date-time (timeQuery) — 400
// (R1.4.2): пустая строка — не момент времени, а разборщик oapi-codegen
// принимал её как отсутствие параметра и отвечал 200 на неверный по схеме
// запрос (Schemathesis, негативный проход supportListAuditLog: «to=»).
func dropEmptyQuery(next http.Handler, pw httpx.ProblemWriter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		changed := false
		for k, vs := range q {
			if timeQuery[k] && slices.Contains(vs, "") {
				pw.Write(w, r, apperr.Wrap(apperr.BadRequest, fmt.Errorf("%w: %s", errEmptyTime, k)))
				return
			}
			if arrayQuery[k] && !slices.ContainsFunc(vs, func(v string) bool { return v != "" }) {
				q.Del(k)
				changed = true
			}
		}
		if changed {
			r = r.Clone(r.Context())
			r.URL.RawQuery = q.Encode()
		}
		next.ServeHTTP(w, r)
	})
}

func (m authMux) ServeHTTP(w http.ResponseWriter, r *http.Request) { m.mux.ServeHTTP(w, r) }

// paramError — вид ошибки разбора параметров: отсутствующий обязательный
// заголовок If-Match — 428 PreconditionRequired (изменение без версии
// ресурса), всё прочее — 400 BadRequest.
func paramError(err error) error {
	var missing *api.RequiredHeaderError
	if errors.As(err, &missing) && missing.ParamName == "If-Match" {
		return apperr.Wrap(apperr.PreconditionRequired, err)
	}
	return apperr.Wrap(apperr.BadRequest, err)
}
