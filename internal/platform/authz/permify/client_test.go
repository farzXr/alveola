package permify

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
)

// write — тело ответа поддельного сервера.
func write(t *testing.T, w io.Writer, body string) {
	t.Helper()
	_, err := io.WriteString(w, body)
	assert.NoError(t, err)
}

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(config.Permify{URL: srv.URL, Token: "k", Tenant: "t 1", Timeout: time.Second}, nil)
	require.NoError(t, err)
	return c
}

// Ключ — в заголовке Authorization, арендатор — экранирован в пути.
func TestClient_AuthAndPath(t *testing.T) {
	t.Parallel()
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer k", r.Header.Get("Authorization"))
		assert.Equal(t, "/v1/tenants/t%201/permissions/check", r.URL.EscapedPath())
		var in map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		assert.Equal(t, "view", in["permission"])
		write(t, w, `{"can":"CHECK_RESULT_ALLOWED"}`)
	})
	ok, err := c.Check(t.Context(), Entity{TypeDevice, "d"}, "view", Subject{Type: TypeUser, ID: "u"})
	require.NoError(t, err)
	assert.True(t, ok)
}

// Ответ не 2xx — APIError с кодом и сообщением тела; неизвестный
// результат проверки — ошибка, а не «разрешено».
func TestClient_Errors(t *testing.T) {
	t.Parallel()
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() == "/v1/tenants/t%201/permissions/check" {
			write(t, w, `{"can":"CHECK_RESULT_UNSPECIFIED"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		write(t, w, `{"code":5,"message":"ERROR_CODE_SCHEMA_NOT_FOUND"}`)
	})
	_, err := c.WriteSchema(t.Context(), "entity user {}")
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusNotFound, apiErr.Status)
	assert.Equal(t, 5, apiErr.Code)
	assert.Equal(t, "ERROR_CODE_SCHEMA_NOT_FOUND", apiErr.Message)

	ok, err := c.Check(t.Context(), Entity{TypeDevice, "d"}, "view", Subject{Type: TypeUser, ID: "u"})
	require.Error(t, err)
	assert.False(t, ok)
}

// Недопустимый кортеж и фильтр не уходят в движок.
func TestClient_ValidatesBeforeSend(t *testing.T) {
	t.Parallel()
	c := newTestClient(t, func(http.ResponseWriter, *http.Request) {
		t.Error("запрос не должен был уйти")
	})
	_, err := c.Write(t.Context(), []Tuple{{Entity{TypeSite, "s"}, RelOwner, Subject{Type: TypeUser, ID: "u"}}})
	assert.True(t, errors.Is(err, ErrInvalidTuple))
	_, err = c.Delete(t.Context(), Filter{EntityType: TypeOrganization})
	assert.True(t, errors.Is(err, ErrInvalidTuple))
}

// Чтение и перечень сущностей проходят все страницы.
func TestClient_Pagination(t *testing.T) {
	t.Parallel()
	pages := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Token string `json:"continuous_token"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		pages++
		if in.Token == "" {
			write(t, w, `{"entity_ids":["a","b"],"continuous_token":"next"}`)
			return
		}
		assert.Equal(t, "next", in.Token)
		write(t, w, `{"entity_ids":["c"],"continuous_token":""}`)
	})
	ids, err := c.LookupEntity(t.Context(), TypeSite, "view", Subject{Type: TypeUser, ID: "u"})
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, ids)
	assert.Equal(t, 2, pages)
}

func TestNew_RejectsBadURL(t *testing.T) {
	t.Parallel()
	_, err := New(config.Permify{URL: "permify:3476", Tenant: "t1"}, nil)
	require.Error(t, err)
	_, err = New(config.Permify{URL: "http://permify:3476"}, nil)
	require.Error(t, err, "без арендатора")
}
