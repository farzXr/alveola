package outbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/platform/pg"
)

// Sink — получатель опубликованных записей: на R0–R1 — внутрипроцессная
// шина (platform/msgbus), на R1 — ещё и движок авторизации, на R2 —
// Kafka (10e/06-outbox-publisher.puml: EventSink, RelationSink).
type Sink interface {
	// Publish передаёт пакет записей. Записи упорядочены по (Priority
	// по убыванию, Key, Seq), и в пакете не больше одной записи на ключ.
	// Ошибка означает, что пакет будет передан снова целиком, поэтому
	// получатель обязан быть идемпотентен по Message.ID: повтор
	// возможен и после успеха — если публикатор упал до отметки.
	Publish(ctx context.Context, msgs []Message) error
}

// SinkFunc — функция как Sink.
type SinkFunc func(ctx context.Context, msgs []Message) error

// Publish вызывает f.
func (f SinkFunc) Publish(ctx context.Context, msgs []Message) error { return f(ctx, msgs) }

// PublisherOptions — параметры публикатора. Нулевые значения заменяются
// умолчаниями.
type PublisherOptions struct {
	// Batch — сколько записей берётся в аренду за один цикл (100).
	Batch int
	// Interval — пауза опроса, когда неопубликованных записей нет
	// (200 мс). Задаёт нижнюю границу задержки публикации; SLO
	// публикации — 5 с (07-slo-catalog.md).
	Interval time.Duration
	// Lease — срок аренды (30 с, transactional-outbox.puml). Запись,
	// взятая упавшим публикатором, возвращается в очередь по его
	// истечении.
	Lease time.Duration
	// Kinds — виды записей, которые берёт публикатор; пусто — все. У
	// таблиц tenants и devices два получателя (R1.3.2): доменные события
	// публикует шина процесса serve (KindDomainEvent), отношения — отдельный
	// публикатор отношений (KindRelation). Каждый берёт только свои записи,
	// а условие «голова ключа» проверяется по всем записям ключа.
	Kinds []Kind
	// Role — служебная роль аренды и отметок; пусто — RoleOutboxPublisher
	// (И-3, все исходящие таблицы). Выделенный сервис берёт роль только
	// своей таблицы (R2.5.3: RoleIngestionPublisher), иначе пользователь
	// сервиса читал бы события чужих модулей.
	Role pg.SystemRole
	// MaxBackoff — предельная пауза перед повтором записи, которую Sink
	// отверг (5 мин). Пауза растёт вдвое с каждой попыткой, начиная с Lease.
	MaxBackoff time.Duration
	// Logger — журнал; по умолчанию slog.Default().
	Logger *slog.Logger
	// MeterProvider — метрики; по умолчанию глобальный провайдер,
	// установленный otel.Telemetry.SetGlobal.
	MeterProvider metric.MeterProvider
}

func (o PublisherOptions) withDefaults() PublisherOptions {
	if o.Batch <= 0 {
		o.Batch = 100
	}
	if o.Interval <= 0 {
		o.Interval = 200 * time.Millisecond
	}
	if o.Lease <= 0 {
		o.Lease = 30 * time.Second
	}
	if o.Role == "" {
		o.Role = pg.RoleOutboxPublisher
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = 5 * time.Minute
	}
	if o.MaxBackoff < o.Lease {
		o.MaxBackoff = o.Lease
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.MeterProvider == nil {
		o.MeterProvider = otelapi.GetMeterProvider()
	}
	return o
}

// Publisher публикует записи одной исходящей таблицы.
//
// Публикатор работает под служебной ролью alveola_outbox_publisher
// (строка И-3 tenant-isolation.md): под общей политикой он видел бы нуль
// строк. Доменные события на R0–R1 публикуются внутри процесса монолита,
// как и шина, которой он их передаёт; отношения движка авторизации — в
// отдельном процессе со своим ServiceAccount (alveola outbox-publisher,
// R1.3.2; 13a, раздел 6.2, п. 4): запись в движок разрешена только ему.
type Publisher struct {
	pool  *pg.Pool
	table Table
	sink  Sink
	opts  PublisherOptions
	kinds []string
	kind  string
	m     metrics
}

// NewPublisher возвращает публикатор таблицы t.outbox, передающий записи
// в sink.
func NewPublisher(pool *pg.Pool, t Table, sink Sink, opts PublisherOptions) (*Publisher, error) {
	if err := t.validate(); err != nil {
		return nil, err
	}
	opts = opts.withDefaults()
	m, err := newMetrics(opts.MeterProvider)
	if err != nil {
		return nil, err
	}
	var kinds []string
	for _, k := range opts.Kinds {
		if k != KindDomainEvent && k != KindRelation {
			return nil, fmt.Errorf("%w: %q", ErrInvalidKind, k)
		}
		kinds = append(kinds, string(k))
	}
	// Метка kind метрик: какие записи публикует этот публикатор — «any»,
	// если все.
	kind := strings.Join(kinds, ",")
	if kind == "" {
		kind = "any"
	}
	return &Publisher{pool: pool, table: t, sink: sink, opts: opts, kinds: kinds, kind: kind, m: m}, nil
}

// Run публикует записи до отмены ctx. Ошибки цикла пишутся в журнал и не
// останавливают публикатор: недоступность базы или получателя —
// временное состояние, а остановка публикатора превратила бы её в
// бессрочную задержку всех событий.
func (p *Publisher) Run(ctx context.Context) error {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		n, err := p.PublishOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			p.opts.Logger.ErrorContext(ctx, "публикация outbox", "table", p.table.String(), "err", err)
		}
		// Полный пакет — вероятно, есть ещё записи: следующий цикл сразу.
		if err == nil && n >= p.opts.Batch {
			timer.Reset(0)
			continue
		}
		timer.Reset(p.opts.Interval)
	}
}

// PublishOnce выполняет один цикл: аренда пакета, передача получателю,
// отметка. Возвращает число опубликованных записей.
//
// Три шага — три отдельные транзакции, и это существенно
// (transactional-outbox.puml): FOR UPDATE снимается на COMMIT, поэтому
// «взять и потом отметить» без аренды не исключает, что две реплики
// возьмут одну запись. Аренда (locked_until) отдаёт запись другой
// реплике только по истечении срока, а падение между арендой и отметкой
// приводит к повторной доставке, а не к потере.
func (p *Publisher) PublishOnce(ctx context.Context) (int, error) {
	msgs, err := p.claim(ctx)
	if err != nil {
		return 0, err
	}
	if len(msgs) == 0 {
		return 0, nil
	}
	ids := make([]uuid.UUID, len(msgs))
	for i, m := range msgs {
		ids[i] = m.ID
	}

	if err := p.sink.Publish(ctx, msgs); err != nil {
		p.m.failures.Add(ctx, int64(len(msgs)), p.m.attrs(p.table, p.kind))
		if ferr := p.fail(ctx, ids, err); ferr != nil {
			return 0, errors.Join(err, ferr)
		}
		return 0, fmt.Errorf("outbox: получатель отверг пакет %s: %w", p.table, err)
	}

	if err := p.markPublished(ctx, ids); err != nil {
		// Записи переданы, но не отмечены: после истечения аренды они
		// будут переданы снова — получатель идемпотентен по ID.
		return 0, err
	}
	now := time.Now()
	for _, m := range msgs {
		p.m.latency.Record(ctx, now.Sub(m.CreatedAt).Seconds(), p.m.attrs(p.table, p.kind))
	}
	return len(msgs), nil
}

// claim берёт в аренду пакет записей — «головы» своих ключей.
//
// Запись берётся, только если у её ключа нет неопубликованной записи с
// меньшим seq (NOT EXISTS): иначе при нескольких репликах вторая взяла
// бы следующую запись ключа, пока первая ещё публикует предыдущую, и
// порядок внутри ключа нарушился бы. Условие не зависит от аренды
// предшественницы, поэтому гонки двух реплик за один ключ нет: пока
// голова не отмечена, следующая запись ключа не берётся никем.
// Следствие — в пакете не больше одной записи на ключ; записи разных
// ключей идут пакетом. Фильтр видов (Kinds) применяется к самой записи, а
// не к её предшественницам: ключи доменных событий и отношений не
// пересекаются, но порядок внутри ключа не должен зависеть от того, кто
// публикует его записи.
func (p *Publisher) claim(ctx context.Context) ([]Message, error) {
	t := p.table.ident()
	var msgs []Message
	// И-3 tenant-isolation.md: аренда записей outbox всех организаций.
	err := p.pool.InSystemTx(ctx, p.opts.Role, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			WITH claimed AS (
			    SELECT o.id FROM `+t+` o
			    WHERE o.published_at IS NULL
			      AND (o.locked_until IS NULL OR o.locked_until < now())
			      AND ($3::text[] IS NULL OR o.kind = ANY($3))
			      AND NOT EXISTS (
			          SELECT 1 FROM `+t+` prev
			          WHERE prev.relation_key = o.relation_key
			            AND prev.published_at IS NULL
			            AND prev.seq < o.seq)
			    ORDER BY o.priority DESC, o.relation_key, o.seq
			    LIMIT $1
			    FOR UPDATE SKIP LOCKED)
			UPDATE `+t+` o
			SET locked_until = now() + make_interval(secs => $2),
			    attempts = o.attempts + 1
			FROM claimed
			WHERE o.id = claimed.id
			RETURNING o.id, o.tenant_id, o.relation_key, o.kind, o.op, o.priority, o.topic,
			          o.event_type, o.payload, o.traceparent, o.created_at, o.seq, o.attempts`,
			p.opts.Batch, p.opts.Lease.Seconds(), p.kinds)
		if err != nil {
			return err
		}
		msgs, err = pgx.CollectRows(rows, scanMessage)
		if err != nil {
			return err
		}
		// Возраст старейшей неопубликованной записи — главный показатель
		// публикатора (10e/06-outbox-publisher.puml, Metrics.PendingAge).
		var age float64
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(EXTRACT(EPOCH FROM now() - min(created_at)), 0)::float8
			FROM `+t+` WHERE published_at IS NULL AND ($1::text[] IS NULL OR kind = ANY($1))`, p.kinds).Scan(&age); err != nil {
			return err
		}
		p.m.pendingAge.Record(ctx, age, p.m.attrs(p.table, p.kind))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("outbox: аренда записей %s: %w", p.table, err)
	}
	// RETURNING не упорядочен: порядок публикации восстанавливается здесь.
	slices.SortFunc(msgs, func(a, b Message) int {
		return cmp.Or(
			cmp.Compare(b.Priority, a.Priority),
			cmp.Compare(a.Key, b.Key),
			cmp.Compare(a.Seq, b.Seq),
		)
	})
	return msgs, nil
}

func scanMessage(row pgx.CollectableRow) (Message, error) {
	var (
		m                             Message
		tenantID                      *uuid.UUID
		kind                          string
		op, topic, eventType, traceID *string
		payload                       []byte
	)
	err := row.Scan(&m.ID, &tenantID, &m.Key, &kind, &op, &m.Priority, &topic,
		&eventType, &payload, &traceID, &m.CreatedAt, &m.Seq, &m.Attempts)
	if err != nil {
		return Message{}, err
	}
	if tenantID != nil {
		m.TenantID = *tenantID
	}
	m.Kind = Kind(kind)
	m.Op = Op(deref(op))
	m.Topic = deref(topic)
	m.EventType = deref(eventType)
	m.Traceparent = deref(traceID)
	m.Payload = payload
	m.CreatedAt = m.CreatedAt.UTC()
	return m, nil
}

// markPublished отмечает переданные записи.
func (p *Publisher) markPublished(ctx context.Context, ids []uuid.UUID) error {
	// И-3 tenant-isolation.md: отметка опубликованных записей.
	err := p.pool.InSystemTx(ctx, p.opts.Role, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE `+p.table.ident()+`
			SET published_at = now(), locked_until = NULL, last_error = NULL
			WHERE id = ANY($1) AND published_at IS NULL`, ids)
		return err
	})
	if err != nil {
		return fmt.Errorf("outbox: отметка опубликованных %s: %w", p.table, err)
	}
	return nil
}

// fail сохраняет причину отказа и откладывает следующую попытку:
// Lease·2^(attempts−1), но не больше MaxBackoff. attempts и last_error
// отделяют «получатель недоступен» от «запись невалидна»
// (transactional-outbox.puml).
func (p *Publisher) fail(ctx context.Context, ids []uuid.UUID, cause error) error {
	// И-3 tenant-isolation.md: учёт неудачной попытки.
	err := p.pool.InSystemTx(ctx, p.opts.Role, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE `+p.table.ident()+`
			SET last_error = $2,
			    locked_until = now() + make_interval(secs => LEAST($3 * power(2, GREATEST(attempts - 1, 0)), $4))
			WHERE id = ANY($1) AND published_at IS NULL`,
			ids, truncate(cause.Error(), maxErrorLen), p.opts.Lease.Seconds(), p.opts.MaxBackoff.Seconds())
		return err
	})
	if err != nil {
		return fmt.Errorf("outbox: учёт отказа %s: %w", p.table, err)
	}
	return nil
}

// maxErrorLen — предел длины last_error в символах: текст ошибки
// получателя не должен раздувать строку очереди.
const maxErrorLen = 1000

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// metrics — показатели публикатора (10e/06-outbox-publisher.puml). Имена
// — 00-conventions.md, раздел 13; экспортёр Prometheus добавляет к ним
// единицу (_seconds) и суффикс счётчика (_total). Метки — имя таблицы
// (столько значений, сколько схем-производителей) и виды записей
// публикатора kind (DOMAIN_EVENT, RELATION, any; R1.3.2): задержка
// публикации отношений — показатель окна отзыва прав (07-slo-catalog.md,
// раздел 5) — отделяется от задержки доменных событий той же таблицы.
type metrics struct {
	pendingAge metric.Float64Gauge
	latency    metric.Float64Histogram
	failures   metric.Int64Counter
}

func newMetrics(mp metric.MeterProvider) (metrics, error) {
	meter := mp.Meter("alveola/internal/platform/outbox")
	pendingAge, err := meter.Float64Gauge("alveola_outbox_pending_age",
		metric.WithUnit("s"),
		metric.WithDescription("Возраст старейшей неопубликованной записи outbox"))
	if err != nil {
		return metrics{}, err
	}
	latency, err := meter.Float64Histogram("alveola_outbox_publish_latency",
		metric.WithUnit("s"),
		metric.WithDescription("Задержка от записи в outbox до публикации"),
		metric.WithExplicitBucketBoundaries(0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60))
	if err != nil {
		return metrics{}, err
	}
	failures, err := meter.Int64Counter("alveola_outbox_failures",
		metric.WithDescription("Записи outbox, которые получатель отверг"))
	if err != nil {
		return metrics{}, err
	}
	return metrics{pendingAge: pendingAge, latency: latency, failures: failures}, nil
}

func (metrics) attrs(t Table, kind string) metric.MeasurementOption {
	return metric.WithAttributes(attribute.String("table", t.String()), attribute.String("kind", kind))
}
