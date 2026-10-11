package httpin

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"alveola/api"
	rl "alveola/internal/gateway/app/ratelimit"
)

// patterns — api.ServeMux, записывающий шаблоны маршрутов порождённого
// сервера.
type patterns []string

func (p *patterns) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	*p = append(*p, pattern)
}

func (p *patterns) ServeHTTP(http.ResponseWriter, *http.Request) {}

// Класс ограничения частоты задан у каждой операции контракта, и перечень
// не содержит лишних (R1.3.11; раздел 2.11: класс задаётся в описании
// маршрута). Новая операция контракта без класса роняет тест — и до
// исправления считается дорогой (RateClass).
func TestRateClasses_EveryOperation(t *testing.T) {
	t.Parallel()
	var got patterns
	api.HandlerWithOptions(api.NewStrictHandler(&Server{}, nil), api.StdHTTPServerOptions{BaseURL: BaseURL, BaseRouter: &got})
	routes := make([]string, 0, len(got))
	for _, p := range got {
		method, path, _ := strings.Cut(p, " ")
		routes = append(routes, method+" "+strings.TrimPrefix(path, BaseURL))
	}
	classified := make([]string, 0, len(rateClasses))
	for p := range rateClasses {
		classified = append(classified, p)
	}
	slices.Sort(routes)
	slices.Sort(classified)
	assert.Equal(t, routes, classified)
}

// RateClass — по шаблону маршрута mux; неизвестный — дорогой.
func TestRateClass(t *testing.T) {
	t.Parallel()
	assert.Equal(t, rl.ClassNormal, RateClass("GET "+BaseURL+"/organizations/{orgId}/devices"))
	assert.Equal(t, rl.ClassExpensive, RateClass("POST "+BaseURL+"/organizations/{orgId}/data-requests"))
	assert.Equal(t, rl.ClassAnonymous, RateClass("POST "+BaseURL+"/organizations"))
	assert.Equal(t, rl.ClassExempt, RateClass("POST "+BaseURL+"/auth/password-reset"))
	assert.Equal(t, rl.ClassExempt, RateClass("POST "+BaseURL+"/devices/bootstrap"))
	assert.Equal(t, rl.ClassExempt, RateClass("POST "+BaseURL+"/devices/firmware/report"))
	assert.Equal(t, rl.ClassNormal, RateClass("POST "+BaseURL+"/organizations/{orgId}/devices/{deviceId}/commands"))
	assert.Equal(t, rl.ClassExpensive, RateClass("GET "+BaseURL+"/organizations/{orgId}/unknown"))
	assert.Equal(t, rl.ClassExpensive, RateClass(""))
}
