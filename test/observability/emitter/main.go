// Команда emitter — источник запросов, трасс и журнала для проверки стека
// наблюдаемости на стенде k3d (scripts/test-observability.sh, R2.6.1,
// R2.6.2). Использует те же пакеты, что приложение: internal/platform/otel
// (OTLP, exemplar, журнал с trace_id) и цепочку middleware
// internal/platform/httpx (Recoverer, RequestID, Trace, AccessLog), —
// поэтому ряды, метки и корреляция на стенде те же, что у alveola serve,
// без его хранилищ.
//
// Слушатели: :8000 — маршруты клиентского API (GET /api/v1/status с
// долей ответов 500, GET /api/v1/devices/{id}); :9090 — служебный:
// /metrics, POST /alertmanager/webhook (принятые уведомления — в журнал и
// в GET /alertmanager/received), POST /emit?error_ratio=… (смена доли
// ошибок без перезапуска). Генератор шлёт EMIT_RPS запросов в секунду на
// свой :8000.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"alveola/internal/platform/config"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/otel"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func envFloat(name string, def float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(name), 64); err == nil {
		return v
	}
	return def
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	tel, cleanup, err := otel.New(ctx, config.Config{
		App:  config.App{Env: "test", InstanceID: os.Getenv("HOSTNAME")},
		Log:  config.Log{Level: "info", Format: "json"},
		OTel: config.OTel{Endpoint: os.Getenv("OTEL_ENDPOINT"), ServiceName: "alveola", SampleRatio: 1},
	}, otel.WithServiceVersion("emitter"))
	if err != nil {
		return err
	}
	defer cleanup()

	var errorRatio atomic.Uint64
	errorRatio.Store(uint64(envFloat("EMIT_ERROR_RATIO", 0) * 1e6))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		if rand.Float64()*1e6 < float64(errorRatio.Load()) { // #nosec G404 -- доля учебных ошибок стенда, не криптография
			tel.Logger.ErrorContext(r.Context(), "учебный отказ: хранилище недоступно")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /api/v1/devices/{id}", func(w http.ResponseWriter, r *http.Request) {
		// ПДн в атрибутах спана и журнала — их обязан вырезать или
		// замаскировать Collector (13a, раздел 7, правило 3).
		trace.SpanFromContext(r.Context()).SetAttributes(
			attribute.String("user.email", "ivan.petrov@example.ru"),
			attribute.String("comment", "звонить +7 (912) 345-67-89"),
		)
		tel.Logger.InfoContext(r.Context(), "чтение устройства владельцем ivan.petrov@example.ru",
			"phone", "+79123456789", "device_id", r.PathValue("id"))
		if r.URL.Query().Get("slow") != "" {
			time.Sleep(600 * time.Millisecond)
		}
		w.WriteHeader(http.StatusOK)
	})
	pw := httpx.ProblemWriterFunc(func(w http.ResponseWriter, _ *http.Request, _ error) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	api := httpx.Chain(mux, httpx.Recoverer(pw, tel.Logger), httpx.RequestID(), httpx.Trace(mux, tel), httpx.AccessLog(tel.Logger))

	var (
		mu       sync.Mutex
		received []json.RawMessage
	)
	ops := http.NewServeMux()
	ops.Handle("GET /metrics", tel.MetricsHandler())
	ops.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	ops.HandleFunc("POST /alertmanager/webhook", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil || !json.Valid(body) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, body)
		mu.Unlock()
		tel.Logger.InfoContext(r.Context(), "уведомление Alertmanager", "authorization", r.Header.Get("Authorization") != "", "bytes", len(body))
		w.WriteHeader(http.StatusOK)
	})
	ops.HandleFunc("GET /alertmanager/received", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(received); err != nil {
			tel.Logger.Warn("ответ со списком уведомлений", "err", err)
		}
	})
	ops.HandleFunc("POST /emit", func(w http.ResponseWriter, r *http.Request) {
		v, err := strconv.ParseFloat(r.URL.Query().Get("error_ratio"), 64)
		if err != nil || v < 0 || v > 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		errorRatio.Store(uint64(v * 1e6))
		tel.Logger.InfoContext(r.Context(), "доля ошибок изменена", "error_ratio", v)
		w.WriteHeader(http.StatusNoContent)
	})

	servers := []*http.Server{
		{Addr: ":8000", Handler: api, ReadHeaderTimeout: 5 * time.Second},
		{Addr: ":9090", Handler: ops, ReadHeaderTimeout: 5 * time.Second},
	}
	errc := make(chan error, len(servers))
	for _, s := range servers {
		go func() {
			if err := s.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}
	go generate(ctx, envFloat("EMIT_RPS", 5))
	tel.Logger.Info("emitter запущен", "otel_endpoint", os.Getenv("OTEL_ENDPOINT"))

	select {
	case <-ctx.Done():
	case err := <-errc:
		return err
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var errs []error
	for _, s := range servers {
		errs = append(errs, s.Shutdown(sctx))
	}
	return errors.Join(errs...)
}

// generate шлёт rps запросов в секунду на свой клиентский слушатель: каждый
// десятый — чтение устройства (ПДн в атрибутах), один из ста — медленный
// (длиннее порога tail sampling), остальные — GET /api/v1/status.
func generate(ctx context.Context, rps float64) {
	if rps <= 0 {
		return
	}
	client := &http.Client{Timeout: 5 * time.Second}
	tick := time.NewTicker(time.Duration(float64(time.Second) / rps))
	defer tick.Stop()
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		path := "/api/v1/status"
		switch {
		case n%100 == 0:
			path = "/api/v1/devices/0198d1c2-7e5f-7000-8000-000000000001?slow=1"
		case n%10 == 0:
			path = "/api/v1/devices/0198d1c2-7e5f-7000-8000-000000000001"
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:8000"+path, nil)
		if err != nil {
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("запрос генератора", "err", err)
			}
			continue
		}
		_, err = io.Copy(io.Discard, resp.Body)
		if cerr := resp.Body.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			slog.Warn("ответ генератору", "err", err)
		}
	}
}
