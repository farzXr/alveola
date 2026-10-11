package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Доступность зависимостей — по тем же проверкам, что готовность:
// 1 — проверка прошла, 0 — нет; при каждом сборе метрик заново.
func TestHealth_Instrument(t *testing.T) {
	t.Parallel()
	tel, _, _ := newTelemetry(t)
	h := NewHealth()
	redisUp := true
	h.AddCheck("postgres", func(context.Context) error { return nil })
	h.AddCheck("redis", func(context.Context) error {
		if redisUp {
			return nil
		}
		return errors.New("отказ соединения")
	})
	require.NoError(t, h.Instrument(tel.MeterProvider))

	scrape := func() string {
		rec := httptest.NewRecorder()
		tel.MetricsHandler().ServeHTTP(rec, newRequest(t, http.MethodGet, "/metrics"))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	body := scrape()
	assert.Regexp(t, `alveola_dependency_up\{dependency="postgres"[^}]*\} 1`, body)
	assert.Regexp(t, `alveola_dependency_up\{dependency="redis"[^}]*\} 1`, body)

	redisUp = false
	assert.Regexp(t, `alveola_dependency_up\{dependency="redis"[^}]*\} 0`, scrape())
}
