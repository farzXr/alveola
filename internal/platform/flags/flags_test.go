package flags_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/flags"
)

// Служба не подключена — все признаки выключены, без ошибки.
func TestNew_OffWithoutURL(t *testing.T) {
	t.Parallel()
	f, err := flags.New(t.Context(), config.Flags{Timeout: time.Second})
	require.NoError(t, err)
	require.IsType(t, flags.Off{}, f)
	on, err := f.Enabled(t.Context(), flags.CorporateSSO, uuid.New())
	require.NoError(t, err)
	assert.False(t, on)
}

// ofrepServer — заглушка OFREP: отвечает по признаку и организации из
// контекста оценки и запоминает контекст последнего запроса.
func ofrepServer(t *testing.T, enabled uuid.UUID, last *map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		var req struct {
			Context map[string]any `json:"context"`
		}
		assert.NoError(t, json.Unmarshal(body, &req))
		*last = req.Context
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/ofrep/v1/evaluate/flags/" + flags.CorporateSSO:
			on := req.Context[flags.TenantAttribute] == enabled.String()
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"key": flags.CorporateSSO, "value": on, "reason": "TARGETING_MATCH"}))
		case "/ofrep/v1/evaluate/flags/broken":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"key": "x", "errorCode": "FLAG_NOT_FOUND"}))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Контекст оценки несёт организацию (targetingKey и tenantId); признака
// нет — выключен без ошибки; отказ службы — ошибка, а не «выключено».
func TestClient_Evaluation(t *testing.T) {
	t.Parallel()
	a, b := uuid.New(), uuid.New()
	var last map[string]any
	srv := ofrepServer(t, a, &last)
	f, err := flags.New(t.Context(), config.Flags{OFREPURL: srv.URL, Timeout: time.Second})
	require.NoError(t, err)

	on, err := f.Enabled(t.Context(), flags.CorporateSSO, a)
	require.NoError(t, err)
	assert.True(t, on)
	assert.Equal(t, a.String(), last["targetingKey"])
	assert.Equal(t, a.String(), last[flags.TenantAttribute])

	on, err = f.Enabled(t.Context(), flags.CorporateSSO, b)
	require.NoError(t, err)
	assert.False(t, on, "признак включён только перечисленным организациям")

	on, err = f.Enabled(t.Context(), "unknown-flag", a)
	require.NoError(t, err)
	assert.False(t, on, "признака нет в файле — выключен")

	_, err = f.Enabled(t.Context(), "broken", a)
	require.Error(t, err, "отказ службы не выдаётся за выключенный признак")

	_, err = f.Enabled(t.Context(), flags.CorporateSSO, uuid.Nil)
	require.Error(t, err, "признак оценивается только для организации")
}
