package httpin_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	identityport "alveola/internal/identity/port"
	identitymocks "alveola/internal/identity/port/mocks"
	"alveola/internal/platform/apperr"
)

func resetRequest(t *testing.T, h http.Handler, body string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/password-reset", strings.NewReader(body)))
	out, err := io.ReadAll(rec.Result().Body) //nolint:bodyclose // тело рекордера закрывать не нужно
	require.NoError(t, err)
	return rec.Code, string(out)
}

// POST /auth/password-reset: 202 без тела для любого корректного адреса —
// ответ не зависит от существования учётной записи (FR-6, US-104);
// неразбираемое тело — 400, адреса нет или он неверный — 422.
func TestRequestPasswordReset(t *testing.T) {
	t.Parallel()
	identity := identitymocks.NewIdentity(t)
	pw := problem.New(slog.New(slog.DiscardHandler))
	h := httpin.NewRecovery(identity, pw, nil, nil).Public()["POST /api/v1/auth/password-reset"]
	require.NotNil(t, h)

	identity.EXPECT().RequestPasswordReset(t.Context(), identityport.RequestPasswordResetRequest{Email: "known@example.test"}).
		Return(identityport.RequestPasswordResetResponse{}, nil).Once()
	identity.EXPECT().RequestPasswordReset(t.Context(), identityport.RequestPasswordResetRequest{Email: "unknown@example.test"}).
		Return(identityport.RequestPasswordResetResponse{}, nil).Once()
	known, knownBody := resetRequest(t, h, `{"email":"known@example.test"}`)
	unknown, unknownBody := resetRequest(t, h, `{"email":"unknown@example.test"}`)
	assert.Equal(t, http.StatusAccepted, known)
	assert.Equal(t, known, unknown)
	assert.Empty(t, knownBody)
	assert.Equal(t, knownBody, unknownBody)

	status, _ := resetRequest(t, h, `{"email":`)
	assert.Equal(t, http.StatusBadRequest, status)
	status, body := resetRequest(t, h, `{}`)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Contains(t, body, `"pointer":"/email"`)

	for _, bad := range []string{`{"email":""}`, `{"email":"x"}`, `{"email":"Иван <a@example.test>"}`} {
		status, body = resetRequest(t, h, bad)
		assert.Equal(t, http.StatusUnprocessableEntity, status, bad)
		assert.Contains(t, body, `"pointer":"/email"`, bad)
	}

	// Отказ модуля передаётся как есть.
	identity.EXPECT().RequestPasswordReset(t.Context(), identityport.RequestPasswordResetRequest{Email: "busy@example.test"}).
		Return(identityport.RequestPasswordResetResponse{}, apperr.New(apperr.Unavailable, "очередь")).Once()
	status, _ = resetRequest(t, h, `{"email":"busy@example.test"}`)
	assert.Equal(t, http.StatusServiceUnavailable, status)
}
