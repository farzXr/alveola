package schemareg

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClient_Requests(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if r.Method == http.MethodPost {
			b, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.NoError(t, json.Unmarshal(b, &body))
		}
		reply := func(status int, text string) {
			w.WriteHeader(status)
			_, err := io.WriteString(w, text)
			assert.NoError(t, err)
		}
		switch r.Method + " " + r.URL.EscapedPath() {
		case "POST /apis/ccompat/v7/subjects/t.v1-value":
			assert.Equal(t, "application/vnd.schemaregistry.v1+json", r.Header.Get("Content-Type"))
			if body["schema"] == "known" {
				reply(http.StatusOK, `{"subject":"t.v1-value","version":1,"id":7,"schema":"known"}`)
				return
			}
			reply(http.StatusNotFound, `{"error_code":40403,"message":"The given schema does not match any schema under the subject"}`)
		case "POST /apis/ccompat/v7/subjects/t.v1-value/versions":
			if body["schema"] == "bad" {
				reply(http.StatusConflict, `{"error_code":409,"message":"Incompatible artifact: t.v1-value [AVRO]"}`)
				return
			}
			reply(http.StatusOK, `{"id":8}`)
		case "GET /apis/ccompat/v7/schemas/ids/8":
			reply(http.StatusOK, `{"schema":"{\"type\":\"string\"}","schemaType":"AVRO"}`)
		case "GET /apis/ccompat/v7/config":
			reply(http.StatusOK, `{"compatibilityLevel":"FULL_TRANSITIVE"}`)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL+"/", nil)
	require.NoError(t, err)
	ctx := t.Context()

	id, err := c.Lookup(ctx, "t.v1-value", "known")
	require.NoError(t, err)
	assert.Equal(t, int32(7), id)
	_, err = c.Lookup(ctx, "t.v1-value", "unknown")
	require.ErrorIs(t, err, ErrNotFound)
	assert.False(t, Temporary(err))

	id, err = c.Register(ctx, "t.v1-value", "good")
	require.NoError(t, err)
	assert.Equal(t, int32(8), id)
	_, err = c.Register(ctx, "t.v1-value", "bad")
	require.ErrorIs(t, err, ErrIncompatible)
	assert.Contains(t, err.Error(), "Incompatible artifact")
	assert.False(t, Temporary(err))

	text, err := c.SchemaByID(ctx, 8)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"string"}`, text)

	mode, err := c.Compatibility(ctx)
	require.NoError(t, err)
	assert.Equal(t, FullTransitive, mode)

	_, err = c.SchemaByID(ctx, 9)
	var re *Error
	require.True(t, errors.As(err, &re))
	assert.Equal(t, http.StatusServiceUnavailable, re.Status)
	assert.True(t, Temporary(err), "5xx — повтор")
}

func TestClient_Unreachable(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := srv.URL
	srv.Close()
	c, err := New(addr, nil)
	require.NoError(t, err)
	_, err = c.Compatibility(t.Context())
	require.Error(t, err)
	assert.True(t, Temporary(err), "сбой соединения — повтор")
}

func TestNew_RejectsBadURL(t *testing.T) {
	t.Parallel()
	for _, u := range []string{"", "registry:8080", "ftp://r", "http://"} {
		_, err := New(u, nil)
		assert.Error(t, err, u)
	}
}
