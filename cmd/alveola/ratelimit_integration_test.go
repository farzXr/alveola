//go:build integration

package main

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// call — запрос с необязательным токеном и ключом идемпотентности;
// возвращает код и заголовки.
func call(t *testing.T, method, url, token string) (int, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(`{}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode, resp.Header
}

// R1.3.11 (05-api-contracts-overview.md, раздел 2.11): ограничение
// частоты клиентского API сквозь процесс serve на счётчиках Redis.
//
//   - Предел организации из тарифа: пробная организация — 50 запросов в
//     секунду; сотня одновременных запросов получает 429 rate-limited с
//     Retry-After, разрешённые — заголовки X-RateLimit-* с пределом 50.
//   - Дорогая операция (выгрузка данных организации): Trial — две в сутки,
//     третья — 429 (операция ещё не реализована, но предел действует до
//     обработчика). Выгрузка своих данных (POST /me/export, маршрут без
//     организации) — так же по счётчику пользователя.
//   - Анонимные пути — общее ведро адреса: 10 запросов в минуту
//     (регистрация организации неверным телом — 422, пока ведро не
//     исчерпано).
func TestServe_RateLimits(t *testing.T) {
	a, base := startApp(t)
	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	org := base + "/api/v1/organizations/" + orgID

	var (
		mu       sync.Mutex
		statuses = map[int]int{}
		limited  http.Header
		allowed  http.Header
		wg       sync.WaitGroup
	)
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, h := call(t, http.MethodGet, org+"/usage", token)
			mu.Lock()
			defer mu.Unlock()
			statuses[st]++
			switch st {
			case http.StatusTooManyRequests:
				limited = h
			case http.StatusOK:
				allowed = h
			}
		}()
	}
	wg.Wait()
	require.Positive(t, statuses[http.StatusTooManyRequests], "сотня одновременных запросов превышает 50 в секунду: %v", statuses)
	require.Positive(t, statuses[http.StatusOK], "%v", statuses)
	assert.NotEmpty(t, limited.Get("Retry-After"))
	assert.Equal(t, "50", limited.Get("X-RateLimit-Limit"))
	assert.Equal(t, "50", allowed.Get("X-RateLimit-Limit"), "разрешённый ответ — с пределом тарифа")
	assert.NotEmpty(t, allowed.Get("X-RateLimit-Reset"))
	time.Sleep(1100 * time.Millisecond) // окно предела в секунду истекло

	for i := range 2 {
		st, h := call(t, http.MethodPost, org+"/data-requests", token)
		assert.NotEqual(t, http.StatusTooManyRequests, st, "дорогая операция %d", i+1)
		assert.Equal(t, "2", h.Get("X-RateLimit-Limit"), "суточный предел — самый строгий")
	}
	st, h := call(t, http.MethodPost, org+"/data-requests", token)
	assert.Equal(t, http.StatusTooManyRequests, st, "третья дорогая операция пробной организации за сутки")
	assert.NotEmpty(t, h.Get("Retry-After"))

	// Выгрузка своих данных — дорогая операция без организации в
	// маршруте: счётчик пользователя, пределы наименьшего тарифа.
	for i := range 2 {
		st, h = call(t, http.MethodPost, base+"/api/v1/me/export", token)
		assert.NotEqual(t, http.StatusTooManyRequests, st, "выгрузка своих данных %d", i+1)
		assert.Equal(t, "2", h.Get("X-RateLimit-Limit"))
	}
	st, h = call(t, http.MethodPost, base+"/api/v1/me/export", token)
	assert.Equal(t, http.StatusTooManyRequests, st, "третья выгрузка своих данных за сутки")
	assert.NotEmpty(t, h.Get("Retry-After"))

	// Регистрация организации — анонимный путь (у субъекта ещё нет
	// организации): общее ведро адреса, в нём уже регистрация выше.
	anon := a.idp.Token(t, uuid.New(), uuid.Nil)
	limitedAt := 0
	for i := range 12 {
		if st, _ := call(t, http.MethodPost, base+"/api/v1/organizations", anon); st == http.StatusTooManyRequests {
			limitedAt = i + 1
			break
		}
	}
	assert.Positive(t, limitedAt, "анонимные пути — не больше 10 запросов в минуту с адреса")
	assert.LessOrEqual(t, limitedAt, 11)
}
