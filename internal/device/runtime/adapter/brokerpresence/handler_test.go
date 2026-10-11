package brokerpresence_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/runtime/adapter/brokerpresence"
	"alveola/internal/device/runtime/domain"
)

type call struct {
	id   uuid.UUID
	kind domain.PresenceKind
	at   time.Time
}

type fakeTracker struct {
	calls []call
	err   error
}

func (f *fakeTracker) OnPresence(_ context.Context, id uuid.UUID, kind domain.PresenceKind, at time.Time) error {
	f.calls = append(f.calls, call{id, kind, at})
	return f.err
}

func post(t *testing.T, h http.Handler, body string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, brokerpresence.Path, strings.NewReader(body)))
	return rec.Code
}

// Тело правила device_presence: подключение, отключение, закрытое самим
// устройством (normal, ssl_closed — штатное), и обнаруженное брокером
// (keepalive_timeout, kicked — обрыв) — вид события и момент брокера;
// сервисные клиенты (не UUID), чужие события и событие без момента —
// 204 без вызова; не JSON — 400; отказ хранилища — 503 (брокер повторит).
func TestHandler(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	at := time.Date(2026, 10, 5, 9, 0, 0, 123e6, time.UTC)
	ms := "1791190800123"
	f := &fakeTracker{}
	h := brokerpresence.Handler(f, nil)

	for _, c := range []struct {
		body string
		kind domain.PresenceKind
	}{
		{`{"event":"client.connected","clientid":"` + id.String() + `","reason":"","timestamp":` + ms + `,"node":"emqx@a"}`, domain.PresenceConnected},
		{`{"event":"client.disconnected","clientid":"` + id.String() + `","reason":"normal","timestamp":` + ms + `}`, domain.PresenceDisconnectedClean},
		{`{"event":"client.disconnected","clientid":"` + id.String() + `","reason":"ssl_closed","timestamp":` + ms + `}`, domain.PresenceDisconnectedClean},
		{`{"event":"client.disconnected","clientid":"` + id.String() + `","reason":"kicked","timestamp":` + ms + `}`, domain.PresenceDisconnectedAbnormal},
		{`{"event":"client.disconnected","clientid":"` + id.String() + `","reason":"keepalive_timeout","timestamp":` + ms + `}`, domain.PresenceDisconnectedAbnormal},
	} {
		f.calls = nil
		require.Equal(t, http.StatusNoContent, post(t, h, c.body), c.body)
		require.Len(t, f.calls, 1, c.body)
		assert.Equal(t, call{id, c.kind, at}, f.calls[0], c.body)
	}

	f.calls = nil
	for _, body := range []string{
		`{"event":"client.connected","clientid":"alveola-runtime-1","timestamp":` + ms + `}`,
		`{"event":"session.subscribed","clientid":"` + id.String() + `","timestamp":` + ms + `}`,
		`{"event":"client.connected","clientid":"` + id.String() + `"}`,
	} {
		assert.Equal(t, http.StatusNoContent, post(t, h, body), body)
	}
	assert.Empty(t, f.calls)
	assert.Equal(t, http.StatusBadRequest, post(t, h, `not json`))
	assert.Equal(t, http.StatusBadRequest, post(t, h, `{"event":"`+strings.Repeat("x", 5000)+`"}`))

	f.err = errors.New("redis недоступен")
	assert.Equal(t, http.StatusServiceUnavailable,
		post(t, h, `{"event":"client.disconnected","clientid":"`+id.String()+`","reason":"normal","timestamp":`+ms+`}`))
}
