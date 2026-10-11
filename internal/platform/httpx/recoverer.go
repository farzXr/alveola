package httpx

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"

	"alveola/internal/platform/apperr"
)

// Recoverer превращает панику обработчика в ответ 500 (через
// ProblemWriter) и запись журнала со стеком вместо разрыва соединения.
// Внешний middleware цепочки: ловит панику и в остальных middleware.
//
// http.ErrAbortHandler пропускается дальше: им обработчик намеренно
// прерывает ответ, и net/http обрабатывает его сам, не печатая стек.
func Recoverer(pw ProblemWriter, logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer recoverPanic(w, r, pw, logger)
			next.ServeHTTP(w, r)
		})
	}
}

// recoverPanic вызывается отложенно: recover() действует только в
// функции, которую вызвал сам defer.
func recoverPanic(w http.ResponseWriter, r *http.Request, pw ProblemWriter, logger *slog.Logger) {
	rec := recover()
	if rec == nil {
		return
	}
	if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
		panic(rec)
	}
	logger.ErrorContext(r.Context(), "паника в обработчике HTTP",
		"panic", fmt.Sprint(rec),
		"stack", string(debug.Stack()),
	)
	pw.Write(w, r, apperr.Wrap(apperr.Internal, fmt.Errorf("паника: %v", rec)))
}
