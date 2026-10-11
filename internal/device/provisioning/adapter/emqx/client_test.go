package emqx_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/adapter/emqx"
)

// fakeAPI — HTTP API EMQX: запреты и сессии в памяти, ответы — как у
// 5.8.6 (проверено на брокере, R1.1.5).
type fakeAPI struct {
	mu       sync.Mutex
	bans     map[string]string
	sessions map[string]bool
	calls    []string
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if u, p, ok := r.BasicAuth(); !ok || u != "key" || p != "secret" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v5/banned":
		var b map[string]string
		raw, _ := io.ReadAll(r.Body) //nolint:errcheck // тест
		_ = json.Unmarshal(raw, &b)  //nolint:errcheck // тест
		if b["as"] != "clientid" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if _, ok := f.bans[b["who"]]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"ALREADY_EXISTS","message":"exists"}`)) //nolint:errcheck // тест
			return
		}
		f.bans[b["who"]] = b["until"]
		_, _ = w.Write(raw) //nolint:errcheck // тест
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v5/banned/clientid/"):
		delete(f.bans, strings.TrimPrefix(r.URL.Path, "/api/v5/banned/clientid/"))
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v5/clients/"):
		if !f.sessions[strings.TrimPrefix(r.URL.Path, "/api/v5/clients/")] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{}`)) //nolint:errcheck // тест
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v5/clients/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/v5/clients/")
		if id == "broken" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if !f.sessions[id] {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"CLIENTID_NOT_FOUND"}`)) //nolint:errcheck // тест
			return
		}
		delete(f.sessions, id)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newClient(t *testing.T) (*emqx.Client, *fakeAPI) {
	t.Helper()
	api := &fakeAPI{bans: map[string]string{}, sessions: map[string]bool{"dev-1": true}}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	c, err := emqx.New(emqx.Config{URL: srv.URL + "/", Key: "key", Secret: "secret"})
	require.NoError(t, err)
	return c, api
}

// Запрет: новый — POST; уже есть (повтор отзыва) — замена с новым сроком.
func TestBan(t *testing.T) {
	c, api := newClient(t)
	first := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	require.NoError(t, c.Ban(t.Context(), "dev-1", first, "certificate revoked: UNBOUND"))
	assert.Equal(t, "2026-10-04T12:00:00Z", api.bans["dev-1"])
	require.NoError(t, c.Ban(t.Context(), "dev-1", first.Add(time.Hour), "повтор"))
	assert.Equal(t, "2026-10-04T13:00:00Z", api.bans["dev-1"], "прежний запрет заменён более длинным")
	assert.Equal(t, []string{"POST /api/v5/banned", "POST /api/v5/banned", "DELETE /api/v5/banned/clientid/dev-1", "POST /api/v5/banned"}, api.calls)
}

// Разрыв: была сессия — true; не было — false без ошибки; отказ API — ошибка.
func TestKick(t *testing.T) {
	c, _ := newClient(t)
	online, err := c.Online(t.Context(), "dev-1")
	require.NoError(t, err)
	assert.True(t, online)
	kicked, err := c.Kick(t.Context(), "dev-1")
	require.NoError(t, err)
	assert.True(t, kicked)
	kicked, err = c.Kick(t.Context(), "dev-1")
	require.NoError(t, err)
	assert.False(t, kicked, "сессии уже нет — не ошибка")
	online, err = c.Online(t.Context(), "dev-1")
	require.NoError(t, err)
	assert.False(t, online)
	_, err = c.Kick(t.Context(), "broken")
	require.Error(t, err)
}

// Неверный ключ API — ошибка, а не молчаливый успех.
func TestUnauthorized(t *testing.T) {
	_, api := newClient(t)
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	c, err := emqx.New(emqx.Config{URL: srv.URL, Key: "key", Secret: "wrong"})
	require.NoError(t, err)
	require.Error(t, c.Ban(t.Context(), "dev-1", time.Now(), "x"))
	_, err = emqx.New(emqx.Config{URL: srv.URL})
	require.Error(t, err)
}
