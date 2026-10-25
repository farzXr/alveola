package problem

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"alveola/internal/platform/apperr"
)

func write(t *testing.T, m *Mapper, r *http.Request, err error) (*httptest.ResponseRecorder, Problem) {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Write(rec, r, err)
	var p Problem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	return rec, p
}

func newRequest(t *testing.T) *http.Request {
	t.Helper()
	return httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/devices/1", http.NoBody)
}

// Каждый вид даёт тип из каталога контракта и код из apperr.
func TestMapper_EveryKind(t *testing.T) {
	t.Parallel()
	m := New(slog.New(slog.DiscardHandler))
	for kind := apperr.Internal; kind <= apperr.PlanFeatureUnavailable; kind++ {
		rec, p := write(t, m, newRequest(t), apperr.New(kind, "x"))
		assert.Equal(t, kind.HTTPStatus(), rec.Code, kind.String())
		assert.Equal(t, kind.HTTPStatus(), p.Status, kind.String())
		assert.Equal(t, ContentType, rec.Header().Get("Content-Type"), kind.String())
		assert.Contains(t, p.Type, TypeBase, kind.String())
		assert.NotEmpty(t, p.Title, kind.String())
	}
}

// Ответ 404 одинаков для любой причины и не раскрывает ни идентификатор,
// ни текст доменной ошибки (FR-51).
func TestMapper_NotFoundIsIndistinguishable(t *testing.T) {
	t.Parallel()
	m := New(slog.New(slog.DiscardHandler))
	_, missing := write(t, m, newRequest(t), apperr.Wrap(apperr.NotFound, errors.New("устройство 42 не существует")))
	_, foreign := write(t, m, newRequest(t), apperr.Wrap(apperr.NotFound, errors.New("устройство 42 принадлежит tenant-B")))
	assert.Equal(t, missing, foreign)
	assert.Equal(t, TypeBase+"not-found", missing.Type)
	assert.NotContains(t, missing.Detail, "42")
}

// Пояснение причины (R0.4.9) заменяет общий detail вида — но не у
// NotFound: пояснение не должно отличать чужой ресурс от несуществующего.
func TestMapper_ExplainedDetail(t *testing.T) {
	t.Parallel()
	m := New(slog.New(slog.DiscardHandler))
	_, p := write(t, m, newRequest(t), apperr.Explained(apperr.Conflict, errors.New("x"), "Нельзя понизить последнего владельца."))
	assert.Equal(t, "Нельзя понизить последнего владельца.", p.Detail)
	assert.Equal(t, TypeBase+"conflict", p.Type)
	_, nf := write(t, m, newRequest(t), apperr.Explained(apperr.NotFound, errors.New("x"), "приглашение истекло"))
	_, plain := write(t, m, newRequest(t), apperr.Wrap(apperr.NotFound, errors.New("x")))
	assert.Equal(t, plain, nf, "пояснение у NotFound не показывается")
}

// Исчерпанный предел тарифа (R0.4.11): 429 quota-exceeded с полем quota
// и пояснением — какой предел исчерпан и его значение (FR-11a).
func TestMapper_QuotaExceeded(t *testing.T) {
	t.Parallel()
	m := New(slog.New(slog.DiscardHandler))
	rec, p := write(t, m, newRequest(t), apperr.OverQuota(apperr.Quota{Resource: "users", Current: 3, Limit: 3},
		errors.New("x"), "Достигнут предел пользователей: 3 из 3."))
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Equal(t, TypeBase+"quota-exceeded", p.Type)
	assert.Equal(t, "Достигнут предел пользователей: 3 из 3.", p.Detail)
	assert.Equal(t, &Quota{Resource: "users", Current: 3, Limit: 3}, p.Quota)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
	assert.JSONEq(t, `{"resource":"users","current":3,"limit":3}`, string(raw["quota"]))
	_, plain := write(t, m, newRequest(t), apperr.Wrap(apperr.RateLimited, errors.New("x")))
	assert.Nil(t, plain.Quota, "у прочих 429 поля quota нет")
}

// Окно истории шире допустимого (R0.6.6): 400 bad-request с полями
// allowedResolution и maxWindowSeconds (схема HistoryRangeProblem) и
// пояснением; у прочих 400 этих полей нет.
func TestMapper_HistoryWindow(t *testing.T) {
	t.Parallel()
	m := New(slog.New(slog.DiscardHandler))
	rec, p := write(t, m, newRequest(t), apperr.TooWide(apperr.Window{AllowedResolution: "day", MaxWindow: 90 * 24 * time.Hour},
		errors.New("x"), "Для разрешения hour окно не шире 90 сут."))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, TypeBase+"bad-request", p.Type)
	assert.Equal(t, "Для разрешения hour окно не шире 90 сут.", p.Detail)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
	assert.JSONEq(t, `"day"`, string(raw["allowedResolution"]))
	assert.JSONEq(t, `7776000`, string(raw["maxWindowSeconds"]))
	rec, _ = write(t, m, newRequest(t), apperr.Wrap(apperr.BadRequest, errors.New("x")))
	assert.NotContains(t, rec.Body.String(), "allowedResolution", "у прочих 400 полей окна нет")
}

// Текст внутренней ошибки остаётся в журнале и не уходит клиенту;
// ошибка без вида — 500.
func TestMapper_InternalIsLoggedNotExposed(t *testing.T) {
	t.Parallel()
	var logBuf bytes.Buffer
	m := New(slog.New(slog.NewJSONHandler(&logBuf, nil)))
	rec, p := write(t, m, newRequest(t), fmt.Errorf("pgx: password authentication failed for user alveola"))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, TypeBase+"internal", p.Type)
	assert.NotContains(t, rec.Body.String(), "password")
	assert.Contains(t, logBuf.String(), "password authentication failed")
}

func TestMapper_ValidationErrors(t *testing.T) {
	t.Parallel()
	m := New(slog.New(slog.DiscardHandler))
	_, p := write(t, m, newRequest(t), apperr.InvalidInput(apperr.Violation{
		Pointer: "/value", Detail: "вне диапазона", Code: "out-of-range",
	}))
	assert.Equal(t, http.StatusUnprocessableEntity, p.Status)
	assert.Equal(t, []FieldError{{Pointer: "/value", Detail: "вне диапазона", Code: "out-of-range"}}, p.Errors)
}

func TestMapper_TraceID(t *testing.T) {
	t.Parallel()
	m := New(slog.New(slog.DiscardHandler))
	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { assert.NoError(t, tp.Shutdown(t.Context())) })
	ctx, span := tp.Tracer("test").Start(t.Context(), "op")
	defer span.End()

	_, p := write(t, m, newRequest(t).WithContext(ctx), apperr.New(apperr.NotFound, "x"))
	assert.Equal(t, span.SpanContext().TraceID().String(), p.TraceID)
}

// Ограничение частоты (R0.5.3): 429 rate-limited с заголовками
// контракта — Retry-After в целых секундах вверх, предел, остаток и
// Unix-время сброса; у исчерпанного предела тарифа заголовков нет.
func TestMapper_RateLimitedHeaders(t *testing.T) {
	t.Parallel()
	m := New(slog.New(slog.DiscardHandler))
	reset := time.Date(2026, 10, 3, 12, 15, 0, 500_000_000, time.UTC)
	rec, p := write(t, m, newRequest(t), apperr.Limited(apperr.RateLimit{
		Limit: 10, Remaining: 0, ResetAt: reset, RetryAfter: 89*time.Second + 300*time.Millisecond,
	}, errors.New("x")))
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Equal(t, TypeBase+"rate-limited", p.Type)
	assert.Nil(t, p.Quota)
	assert.Equal(t, "90", rec.Header().Get("Retry-After"))
	assert.Equal(t, "10", rec.Header().Get("X-RateLimit-Limit"))
	assert.Equal(t, "0", rec.Header().Get("X-RateLimit-Remaining"))
	assert.Equal(t, strconv.FormatInt(reset.Unix()+1, 10), rec.Header().Get("X-RateLimit-Reset"))

	rec, _ = write(t, m, newRequest(t), apperr.Limited(apperr.RateLimit{Limit: 1, RetryAfter: time.Millisecond}, nil))
	assert.Equal(t, "1", rec.Header().Get("Retry-After"), "не меньше секунды")

	rec, _ = write(t, m, newRequest(t), apperr.OverQuota(apperr.Quota{Resource: "devices", Current: 5, Limit: 5}, nil, ""))
	assert.Empty(t, rec.Header().Get("Retry-After"), "у квоты Retry-After нет")
}

// TC-FR51-03 (R0.10.8): недоступность движка прав — 503 authz-unavailable
// с Retry-After (контракт, ответ ServiceUnavailable), а не 403 и не 404.
func TestMapper_UnavailableRetryAfter(t *testing.T) {
	t.Parallel()
	m := New(slog.New(slog.DiscardHandler))
	rec, p := write(t, m, newRequest(t), apperr.Wrap(apperr.Unavailable, errors.New("источник ролей")))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, TypeBase+"authz-unavailable", p.Type)
	assert.Equal(t, strconv.Itoa(UnavailableRetryAfter), rec.Header().Get("Retry-After"))

	rec, _ = write(t, m, newRequest(t), apperr.Wrap(apperr.NotFound, errors.New("x")))
	assert.Empty(t, rec.Header().Get("Retry-After"), "у 404 Retry-After нет: он выдал бы отличие ответа")
}

// Конфликт с удерживающими ресурсами (FR-59, R1.3.5): тип site-not-empty
// схемы SiteDeleteConflict, перечень blockingReferences и пояснение.
func TestMapper_SiteNotEmpty(t *testing.T) {
	t.Parallel()
	m := New(slog.New(slog.DiscardHandler))
	rec, p := write(t, m, newRequest(t), apperr.Blocked([]apperr.Reference{{Type: "device", ID: "d1"}, {Type: "rule", ID: "r1"}},
		errors.New("x"), "Открепите устройства."))
	assert.Equal(t, 409, rec.Code)
	assert.Equal(t, TypeBase+"site-not-empty", p.Type)
	assert.Equal(t, "Открепите устройства.", p.Detail)
	assert.Equal(t, []BlockingReference{{ResourceType: "device", ResourceID: "d1"}, {ResourceType: "rule", ResourceID: "r1"}},
		p.BlockingReferences)
	_, plain := write(t, m, newRequest(t), apperr.Wrap(apperr.Conflict, errors.New("x")))
	assert.Equal(t, TypeBase+"conflict", plain.Type, "конфликт без ссылок — общий тип")
	assert.Empty(t, plain.BlockingReferences)
}
