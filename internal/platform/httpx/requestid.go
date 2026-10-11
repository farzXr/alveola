package httpx

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"alveola/internal/platform/otel"
)

// HeaderRequestID — заголовок идентификатора запроса.
const HeaderRequestID = "X-Request-ID"

// maxRequestIDLen ограничивает принятый извне идентификатор: значение
// попадает в каждую запись журнала.
const maxRequestIDLen = 128

type requestIDKey struct{}

// RequestID присваивает запросу идентификатор: принимает X-Request-ID
// от вызывающего (балансировщик, мобильное приложение), если он
// корректен, иначе порождает UUIDv7. Идентификатор возвращается в
// заголовке ответа и попадает в каждую запись журнала (request_id).
//
// Принятому извне значению не доверяют ни в чём, кроме корреляции:
// проверяются только длина и набор символов, чтобы значение не ломало
// журнал.
func RequestID() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get(HeaderRequestID)
			if !validRequestID(id) {
				id = newRequestID()
			}
			w.Header().Set(HeaderRequestID, id)
			ctx := context.WithValue(r.Context(), requestIDKey{}, id)
			ctx = otel.WithLogAttrs(ctx, slog.String("request_id", id))
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequestIDFromContext возвращает идентификатор запроса или пустую
// строку вне RequestID.
func RequestIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string) //nolint:errcheck // отсутствие значения — пустая строка
	return id
}

func newRequestID() string {
	id, err := uuid.NewV7()
	if err != nil {
		// NewV7 отказывает только при сбое источника случайности; тогда
		// и NewRandom паникует — это отказ процесса, а не запроса.
		return uuid.NewString()
	}
	return id.String()
}

func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '.', c == ':':
		default:
			return false
		}
	}
	return true
}
