package httpx

import (
	"log/slog"
	"net/http"

	"github.com/felixge/httpsnoop"
)

// AccessLog пишет запись журнала на каждый запрос: метод, шаблон
// маршрута, код ответа, размер и длительность. trace_id, span_id и
// request_id добавляет журнал из контекста, поэтому AccessLog стоит
// после Trace и RequestID.
//
// В журнал не попадают ни фактический путь, ни строка запроса: в них
// бывают токены приглашений и идентификаторы, а шаблона маршрута
// достаточно для разбора (13a-technology-stack.md, раздел 7, правило 3).
//
// httpsnoop оборачивает ResponseWriter, сохраняя http.Flusher,
// http.Hijacker и io.ReaderFrom исходного: самописная обёртка их
// теряет, и потоковые ответы перестают работать.
func AccessLog(logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			m := httpsnoop.CaptureMetrics(next, w, r)
			level := slog.LevelInfo
			if m.Code >= http.StatusInternalServerError {
				level = slog.LevelError
			}
			route := r.Pattern
			if route == "" {
				route = "unmatched"
			}
			logger.LogAttrs(r.Context(), level, "запрос HTTP",
				slog.String("method", r.Method),
				slog.String("route", route),
				slog.Int("status", m.Code),
				slog.Int64("bytes", m.Written),
				slog.Float64("duration_ms", float64(m.Duration.Microseconds())/1000),
			)
		})
	}
}
