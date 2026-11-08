package httpx

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// checkTimeout ограничивает одну проверку готовности: зонд Kubernetes
// ждёт ответа секунду по умолчанию, и зависшая зависимость не должна
// подвешивать сам зонд.
const checkTimeout = 2 * time.Second

// Check — проверка готовности зависимости (Ping пула PostgreSQL и т. п.).
type Check func(ctx context.Context) error

// Health отвечает на зонды Kubernetes на служебном слушателе:
//
//   - /healthz (liveness) — процесс жив и обслуживает запросы. Не
//     проверяет зависимости: отказ базы не лечится перезапуском пода, а
//     одновременный перезапуск всех реплик превратил бы отказ базы в
//     полную недоступность;
//   - /readyz (readiness) — зависимости доступны и процесс не
//     останавливается. По SIGTERM готовность снимается первой, чтобы
//     балансировщик перестал направлять новые запросы.
type Health struct {
	mu           sync.RWMutex
	checks       map[string]Check
	startup      map[string]<-chan struct{}
	shuttingDown atomic.Bool
}

// NewHealth возвращает зонды без проверок.
func NewHealth() *Health {
	return &Health{checks: map[string]Check{}, startup: map[string]<-chan struct{}{}}
}

// AddStartup добавляет условие запуска name: готовности нет, пока ready не
// закрыт (слушатель занял порт, R2.5.5). Это не зависимость: в метрику
// доступности зависимостей условие не входит.
func (h *Health) AddStartup(name string, ready <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.startup[name] = ready
}

// AddCheck добавляет проверку готовности name.
func (h *Health) AddCheck(name string, c Check) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.checks[name] = c
}

// SetShuttingDown снимает готовность: процесс останавливается.
func (h *Health) SetShuttingDown() { h.shuttingDown.Store(true) }

// Liveness — обработчик /healthz.
func (h *Health) Liveness() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeHealth(w, http.StatusOK, healthBody{Status: "ok"})
	})
}

type healthBody struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks,omitempty"`
}

// Readiness — обработчик /readyz. Текст ошибки зависимости в ответ не
// попадает: служебный слушатель не публикуется, но сообщение драйвера
// может содержать адрес и имя пользователя базы.
func (h *Health) Readiness() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.shuttingDown.Load() {
			writeHealth(w, http.StatusServiceUnavailable, healthBody{Status: "shutting_down"})
			return
		}
		h.mu.RLock()
		checks := make(map[string]Check, len(h.checks))
		for name, c := range h.checks {
			checks[name] = c
		}
		startup := make(map[string]<-chan struct{}, len(h.startup))
		for name, ch := range h.startup {
			startup[name] = ch
		}
		h.mu.RUnlock()

		body := healthBody{Status: "ready", Checks: map[string]string{}}
		status := http.StatusOK
		for name, ch := range startup {
			select {
			case <-ch:
				body.Checks[name] = "ok"
			default:
				body.Checks[name] = "starting"
				body.Status = "not_ready"
				status = http.StatusServiceUnavailable
			}
		}
		for name, c := range checks {
			ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
			err := c(ctx)
			cancel()
			if err != nil {
				body.Checks[name] = "fail"
				body.Status = "not_ready"
				status = http.StatusServiceUnavailable
				continue
			}
			body.Checks[name] = "ok"
		}
		writeHealth(w, status, body)
	})
}

func writeHealth(w http.ResponseWriter, status int, body healthBody) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		// Ответ уже начат: ошибку записи (клиент закрыл соединение)
		// сообщить некому, зонд повторит запрос.
		return
	}
}
