package otel

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
)

// Ключи сквозных значений журнала (00-conventions.md, раздел 9). Их
// разрешено писать в журнал и атрибуты спанов, в отличие от адресов,
// телефонов и значений телеметрии (13a-technology-stack.md, раздел 7,
// правило 3).
const (
	KeyTraceID  = "trace_id"
	KeySpanID   = "span_id"
	KeyTenantID = "tenant_id"
	KeyUserID   = "user_id"
	KeyDeviceID = "device_id"
)

type logAttrsKey struct{}

// WithLogAttrs возвращает контекст, записи журнала в котором получают
// attrs. Значение с тем же ключом заменяет прежнее: повторная установка
// tenant_id не даёт двух полей.
func WithLogAttrs(ctx context.Context, attrs ...slog.Attr) context.Context {
	prev := LogAttrs(ctx)
	merged := make([]slog.Attr, 0, len(prev)+len(attrs))
	for _, p := range prev {
		if !hasKey(attrs, p.Key) {
			merged = append(merged, p)
		}
	}
	merged = append(merged, attrs...)
	return context.WithValue(ctx, logAttrsKey{}, merged)
}

// LogAttrs — значения, помещённые в контекст WithLogAttrs.
func LogAttrs(ctx context.Context) []slog.Attr {
	attrs, _ := ctx.Value(logAttrsKey{}).([]slog.Attr) //nolint:errcheck // отсутствие значения — пустой перечень
	return attrs
}

func hasKey(attrs []slog.Attr, key string) bool {
	for _, a := range attrs {
		if a.Key == key {
			return true
		}
	}
	return false
}

// WithTenantID добавляет tenant_id в записи журнала. Вызывается
// middleware контекста организации Gateway после разбора субъекта.
func WithTenantID(ctx context.Context, id uuid.UUID) context.Context {
	return WithLogAttrs(ctx, slog.String(KeyTenantID, id.String()))
}

// WithUserID добавляет user_id в записи журнала.
func WithUserID(ctx context.Context, id uuid.UUID) context.Context {
	return WithLogAttrs(ctx, slog.String(KeyUserID, id.String()))
}

// WithDeviceID добавляет device_id в записи журнала.
func WithDeviceID(ctx context.Context, id uuid.UUID) context.Context {
	return WithLogAttrs(ctx, slog.String(KeyDeviceID, id.String()))
}

// contextHandler дополняет запись значениями из контекста: trace_id и
// span_id текущего спана и сквозными значениями WithLogAttrs. По
// trace_id Grafana переходит от трассы в Tempo к журналу в Loki и
// обратно.
//
// Ограничение: если журнал получен через Logger.WithGroup, значения из
// контекста попадают внутрь группы — slog добавляет атрибуты записи к
// текущей группе. Поэтому группы в журнале не используются для
// верхнего уровня, а только для вложенных значений (slog.Group).
type contextHandler struct {
	next slog.Handler
}

func (h contextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(
			slog.String(KeyTraceID, sc.TraceID().String()),
			slog.String(KeySpanID, sc.SpanID().String()),
		)
	}
	if attrs := LogAttrs(ctx); len(attrs) > 0 {
		r.AddAttrs(attrs...)
	}
	return h.next.Handle(ctx, r)
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return contextHandler{next: h.next.WithAttrs(attrs)}
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{next: h.next.WithGroup(name)}
}

// levelHandler отсекает записи ниже уровня. Нужен мосту otelslog: его
// Enabled не знает уровня журнала процесса, и без фильтра отладочные
// записи уходили бы в Collector при log.level=info.
type levelHandler struct {
	level slog.Leveler
	next  slog.Handler
}

func (h levelHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.level.Level() && h.next.Enabled(ctx, level)
}

func (h levelHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.next.Handle(ctx, r)
}

func (h levelHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return levelHandler{level: h.level, next: h.next.WithAttrs(attrs)}
}

func (h levelHandler) WithGroup(name string) slog.Handler {
	return levelHandler{level: h.level, next: h.next.WithGroup(name)}
}
