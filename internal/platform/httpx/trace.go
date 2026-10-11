package httpx

import (
	"fmt"
	"net/http"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"alveola/internal/platform/otel"
)

// Trace создаёт серверный спан и метрики HTTP (otelhttp) с именем спана
// и меткой http.route из шаблона маршрута — r.Pattern, а не из
// фактического пути: путь с device_id дал бы по ряду метрики на каждое
// устройство (13a-technology-stack.md, раздел 3.1, правило 3).
//
// Почему нужен mux. ServeMux заполняет r.Pattern только у той копии
// запроса, которую получает сам, — после всех middleware. otelhttp
// видит шаблон лишь когда стоит непосредственно перед ServeMux, а по
// соглашению между ними журнал, аутентификация и контекст организации,
// каждый со своим r.WithContext. Поэтому шаблон вычисляется заранее
// (mux.Handler — поиск без вызова обработчика) и записывается в
// r.Pattern до otelhttp; ServeMux потом запишет то же значение.
func Trace(mux *http.ServeMux, tel *otel.Telemetry) Middleware {
	return func(next http.Handler) http.Handler {
		instrumented := otelhttp.NewHandler(markPanics(next), "http.server",
			otelhttp.WithTracerProvider(tel.TracerProvider),
			otelhttp.WithMeterProvider(tel.MeterProvider),
			otelhttp.WithPropagators(tel.Propagator),
			otelhttp.WithSpanNameFormatter(spanName),
		)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, pattern := mux.Handler(r)
			r = r.WithContext(r.Context()) // копия: исходный запрос не меняется
			r.Pattern = pattern
			instrumented.ServeHTTP(w, r)
		})
	}
}

// spanName — «МЕТОД шаблон» по семантическим соглашениям HTTP; для
// запроса без маршрута — только метод.
func spanName(_ string, r *http.Request) string {
	switch {
	case r.Pattern == "":
		return r.Method
	case strings.Contains(r.Pattern, " "):
		return r.Pattern // шаблон уже содержит метод: "GET /api/v1/devices/{id}"
	default:
		return r.Method + " " + r.Pattern
	}
}

// markPanics помечает спан ошибкой при панике и передаёт панику дальше —
// Recoverer, стоящему снаружи. Без этого трасса запроса, завершившегося
// паникой, выглядела бы успешной, и tail sampling в Collector её бы не
// сохранил (13a, раздел 7, правило 2).
func markPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer markSpanOnPanic(r)
		next.ServeHTTP(w, r)
	})
}

// markSpanOnPanic вызывается отложенно (см. recoverPanic).
func markSpanOnPanic(r *http.Request) {
	if rec := recover(); rec != nil {
		span := trace.SpanFromContext(r.Context())
		span.RecordError(fmt.Errorf("паника: %v", rec))
		span.SetStatus(codes.Error, "panic")
		panic(rec)
	}
}
