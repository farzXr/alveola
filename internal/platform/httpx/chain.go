package httpx

import (
	"net/http"
	"strings"
)

// Middleware оборачивает обработчик.
type Middleware func(http.Handler) http.Handler

// Chain оборачивает h цепочкой mws. Первый элемент — внешний: запрос
// проходит mws[0], mws[1], …, h, ответ — в обратном порядке. Порядок
// записи совпадает с порядком исполнения, как в 00-conventions.md,
// раздел 14.
func Chain(h http.Handler, mws ...Middleware) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// Router — группа маршрутов поверх http.ServeMux: общий префикс пути и
// общие middleware. Маршруты регистрируются в самом ServeMux, поэтому
// конфликт шаблонов обнаруживается при регистрации (паника ServeMux), а
// не при первом запросе, и r.Pattern заполняется как обычно.
type Router struct {
	mux    *http.ServeMux
	prefix string
	mws    []Middleware
}

// NewRouter возвращает корневую группу без префикса и middleware.
func NewRouter(mux *http.ServeMux) *Router {
	return &Router{mux: mux}
}

// Group возвращает вложенную группу: префикс дописывается к префиксу
// родителя, middleware — после middleware родителя.
func (r *Router) Group(prefix string, mws ...Middleware) *Router {
	all := make([]Middleware, 0, len(r.mws)+len(mws))
	all = append(all, r.mws...)
	all = append(all, mws...)
	return &Router{mux: r.mux, prefix: r.prefix + prefix, mws: all}
}

// Handle регистрирует обработчик. pattern — шаблон ServeMux с методом
// или без: "GET /devices/{id}" в группе "/api/v1" становится
// "GET /api/v1/devices/{id}".
func (r *Router) Handle(pattern string, h http.Handler) {
	r.mux.Handle(r.join(pattern), Chain(h, r.mws...))
}

// HandleFunc — Handle для функции.
func (r *Router) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	r.Handle(pattern, http.HandlerFunc(h))
}

// join подставляет префикс группы между методом и путём.
func (r *Router) join(pattern string) string {
	if method, path, ok := strings.Cut(pattern, " "); ok {
		return method + " " + r.prefix + strings.TrimLeft(path, " ")
	}
	return r.prefix + pattern
}
