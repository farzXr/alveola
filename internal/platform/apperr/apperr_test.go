package apperr

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// Таблица 00-conventions.md, раздел 8, — построчно.
func TestKind_Mapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind Kind
		http int
		grpc codes.Code
	}{
		{NotFound, http.StatusNotFound, codes.NotFound},
		{Invalid, http.StatusUnprocessableEntity, codes.InvalidArgument},
		{Conflict, http.StatusConflict, codes.FailedPrecondition},
		{Forbidden, http.StatusForbidden, codes.PermissionDenied},
		{Unauthenticated, http.StatusUnauthorized, codes.Unauthenticated},
		{StepUpRequired, http.StatusUnauthorized, codes.Unauthenticated},
		{QuotaExceeded, http.StatusTooManyRequests, codes.ResourceExhausted},
		{RateLimited, http.StatusTooManyRequests, codes.ResourceExhausted},
		{Unavailable, http.StatusServiceUnavailable, codes.Unavailable},
		{Internal, http.StatusInternalServerError, codes.Internal},
		{BadRequest, http.StatusBadRequest, codes.InvalidArgument},
		{TenantSuspended, http.StatusForbidden, codes.PermissionDenied},
		{TenantBlocked, http.StatusForbidden, codes.PermissionDenied},
		{PreconditionFailed, http.StatusPreconditionFailed, codes.Aborted},
		{PreconditionRequired, http.StatusPreconditionRequired, codes.FailedPrecondition},
		{PlanFeatureUnavailable, http.StatusForbidden, codes.PermissionDenied},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.http, tc.kind.HTTPStatus(), tc.kind.String())
		assert.Equal(t, tc.grpc, tc.kind.GRPCCode(), tc.kind.String())
	}
	assert.Len(t, cases, len(kinds), "каждый вид покрыт тестом")
}

func TestKind_UnknownIsInternal(t *testing.T) {
	t.Parallel()
	unknown := Kind(200)
	assert.Equal(t, "Internal", unknown.String())
	assert.Equal(t, http.StatusInternalServerError, unknown.HTTPStatus())
	assert.Equal(t, codes.Internal, unknown.GRPCCode())
}

var errDeviceNotFound = errors.New("устройство не найдено")

func TestWrap_KeepsCause(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("GetDevice: %w", Wrap(NotFound, errDeviceNotFound))

	assert.Equal(t, NotFound, KindOf(err), "вид виден сквозь обёртки fmt.Errorf")
	assert.True(t, Is(err, NotFound))
	assert.ErrorIs(t, err, errDeviceNotFound, "доменная причина доступна через errors.Is")
	assert.Contains(t, err.Error(), "NotFound: устройство не найдено")
}

func TestKindOf_WithoutKindIsInternal(t *testing.T) {
	t.Parallel()
	assert.Equal(t, Internal, KindOf(errors.New("сбой драйвера")))
	assert.False(t, Is(nil, Internal), "nil не является ошибкой никакого вида")
}

func TestWrap_NilIsNil(t *testing.T) {
	t.Parallel()
	assert.NoError(t, Wrap(Internal, nil))
}

func TestInvalidInput_Violations(t *testing.T) {
	t.Parallel()
	v := Violation{Pointer: "/value", Detail: "вне диапазона", Code: "out-of-range"}
	err := fmt.Errorf("CreateRule: %w", InvalidInput(v))
	assert.Equal(t, Invalid, KindOf(err))
	assert.Equal(t, []Violation{v}, ViolationsOf(err))
	assert.Nil(t, ViolationsOf(errors.New("x")))
}

func TestNew(t *testing.T) {
	t.Parallel()
	err := New(Unavailable, "движок авторизации не отвечает")
	assert.Equal(t, Unavailable, KindOf(err))
	assert.Equal(t, "Unavailable: движок авторизации не отвечает", err.Error())
}

// Explained хранит пояснение для клиента; nil-причина — nil.
func TestExplained(t *testing.T) {
	t.Parallel()
	cause := errors.New("последний владелец")
	err := Explained(Conflict, cause, "пояснение")
	assert.Equal(t, Conflict, KindOf(err))
	assert.Equal(t, "пояснение", DetailOf(fmt.Errorf("обёртка: %w", err)))
	assert.ErrorIs(t, err, cause)
	assert.Empty(t, DetailOf(Wrap(Conflict, cause)))
	assert.NoError(t, Explained(Conflict, nil, "x"))
}

// OverQuota — QuotaExceeded с пределом и пояснением; у прочих ошибок
// предела нет.
func TestOverQuota(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("обёртка: %w", OverQuota(Quota{Resource: "users", Current: 5, Limit: 5}, nil, "предел 5"))
	assert.Equal(t, QuotaExceeded, KindOf(err))
	q, ok := QuotaOf(err)
	require.True(t, ok)
	assert.Equal(t, Quota{Resource: "users", Current: 5, Limit: 5}, q)
	assert.Equal(t, "предел 5", DetailOf(err))
	_, ok = QuotaOf(Wrap(QuotaExceeded, errors.New("x")))
	assert.False(t, ok)
	_, ok = QuotaOf(errors.New("x"))
	assert.False(t, ok)
}

// TooWide — BadRequest с допустимым окном истории и пояснением (R0.6.6);
// у прочих ошибок окна нет.
func TestTooWide(t *testing.T) {
	t.Parallel()
	w := Window{AllowedResolution: "hour", MaxWindow: 24 * time.Hour}
	err := fmt.Errorf("обёртка: %w", TooWide(w, nil, "окно не шире 24 ч"))
	assert.Equal(t, BadRequest, KindOf(err))
	got, ok := WindowOf(err)
	require.True(t, ok)
	assert.Equal(t, w, got)
	assert.Equal(t, "окно не шире 24 ч", DetailOf(err))
	_, ok = WindowOf(Wrap(BadRequest, errors.New("x")))
	assert.False(t, ok)
}

func TestLimited(t *testing.T) {
	t.Parallel()
	reset := time.Date(2026, 10, 3, 12, 15, 0, 0, time.UTC)
	rl := RateLimit{Limit: 10, Remaining: 0, ResetAt: reset, RetryAfter: 90 * time.Second}
	err := fmt.Errorf("обёртка: %w", Limited(rl, nil))
	assert.Equal(t, RateLimited, KindOf(err))
	got, ok := RateLimitOf(err)
	require.True(t, ok)
	assert.Equal(t, rl, got)
	assert.Equal(t, http.StatusTooManyRequests, KindOf(err).HTTPStatus())
	_, ok = RateLimitOf(Wrap(RateLimited, errors.New("x")))
	assert.False(t, ok)
	_, ok = QuotaOf(err)
	assert.False(t, ok, "у ограничения частоты нет предела тарифа")
}

// Blocked — Conflict с удерживающими ресурсами (R1.3.5).
func TestBlocked(t *testing.T) {
	t.Parallel()
	refs := []Reference{{Type: "device", ID: "d1"}}
	err := fmt.Errorf("обёртка: %w", Blocked(refs, errors.New("x"), "пояснение"))
	assert.True(t, Is(err, Conflict))
	got, ok := ReferencesOf(err)
	assert.True(t, ok)
	assert.Equal(t, refs, got)
	assert.Equal(t, "пояснение", DetailOf(err))
	_, ok = ReferencesOf(Wrap(Conflict, errors.New("x")))
	assert.False(t, ok)
}
