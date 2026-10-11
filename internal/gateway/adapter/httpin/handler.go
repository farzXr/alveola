package httpin

import (
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"alveola/api"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/httpx"
)

// BaseURL — префикс клиентского API (servers в alveola-api.yaml;
// 00-conventions.md, раздел 14).
const BaseURL = "/api/v1"

// Register регистрирует маршруты всех операций контракта на mux.
//
// Маршруты ложатся прямо в mux слушателя, а не во вложенный: httpx.Trace
// берёт шаблон маршрута у mux слушателя (r.Pattern), и спан получает имя
// «GET /api/v1/organizations/{orgId}/telemetry/latest», а не префикса.
//
// auth оборачивает обработчик каждой операции ДО разбора параметров:
// генератор применяет собственные Middlewares уже после разбора, и
// запрос без токена с неверным параметром получал бы 422 вместо 401 —
// неаутентифицированный клиент узнавал бы правила валидации. Поэтому
// обёртка ставится при регистрации (authMux).
//
// Ошибки — единственным ProblemWriter (00-conventions.md, раздел 8):
// неразбираемый параметр или тело — apperr.BadRequest (400 bad-request:
// «синтаксически некорректен», ответ BadRequest контракта), ошибка
// обработчика — по её виду; нереализованная операция — NotFound с
// предупреждением в журнале.
func Register(mux *http.ServeMux, si api.StrictServerInterface, pw httpx.ProblemWriter, logger *slog.Logger, auth httpx.Middleware) {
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
		BaseRouter: authMux{mux: mux, auth: auth},
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			pw.Write(w, r, apperr.Wrap(apperr.BadRequest, err))
		},
	})
}

// authMux — api.ServeMux, который регистрирует каждый маршрут в mux
// слушателя обёрнутым в auth.
type authMux struct {
	mux  *http.ServeMux
	auth httpx.Middleware
}

func (m authMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.mux.Handle(pattern, m.auth(dropEmptyQuery(http.HandlerFunc(h))))
}

// dropEmptyQuery убирает из запроса параметры с пустым значением
// («?deviceIds=»): для массива в стиле form пустое значение — массив без
// элементов, то есть «фильтра нет» (контракт прямо говорит это о
// siteIds), а разборщик oapi-codegen пытался бы разобрать пустую строку
// как UUID и отвечал бы 400 на допустимый по схеме запрос (найдено
// Schemathesis, R0.3.7). Для скалярного параметра пустое значение
// недопустимо (allowEmptyValue в контракте не задан) и равнозначно
// отсутствию параметра — действует его умолчание.
func dropEmptyQuery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		changed := false
		for k, vs := range q {
			if !slices.ContainsFunc(vs, func(v string) bool { return v != "" }) {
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
