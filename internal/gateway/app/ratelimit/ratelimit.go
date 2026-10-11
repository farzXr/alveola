// Package ratelimit — ограничение частоты клиентского API Gateway (C4 L4
// 10a/08-rate-limiter.puml; 05-api-contracts-overview.md, раздел 2.11;
// 13a-technology-stack.md, раздел 11.3; R1.3.11).
//
// Три уровня из четырёх раздела 2.11 (четвёртый — публикация показаний —
// на брокере):
//
//   - клиентский API — ключ организация, предел из тарифа (Trial 50,
//     Basic 100, Pro 300, Enterprise не менее 300 запросов в секунду);
//     у маршрутов без организации (/me, выход) — ключ пользователь из
//     сессии или токена с пределами наименьшего тарифа;
//   - анонимные пути — ключи адрес и подсеть /24 (у IPv6 /64), 10 запросов
//     в минуту на адрес;
//   - дорогие операции — ключ организация (без организации —
//     пользователь) и операция, в сутки: Trial 2, Basic 5, Pro 20,
//     Enterprise 20.
//
// Прослойка стоит после контекста организации и проверки её состояния и
// до решения о доступе (13a, раздел 11.3: `authn → step-up → tenantctx →
// tenant-status → ratelimit → scope → idempotency`): запросы сверх
// предела не нагружают движок авторизации, а тариф берётся из уже
// прочитанного состояния организации (tenantctx.Context.Plan) — второго
// обращения за тарифом нет (10a/08, TenantPlanSource).
//
// Счётчики — общий для реплик Redis (platform/ratelimit: окно и решение —
// одним сценарием). Отказ Redis — процессный счётчик реплики с пределом,
// делённым на ожидаемое число реплик (10a/08, storeFailureRule): ни
// снятия пределов, ни отказа обслуживания.
package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/gateway/app/tenantctx"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/httpx"
	prl "alveola/internal/platform/ratelimit"
	tenantport "alveola/internal/tenant/port"
)

// Class — класс операции (10a/08, RequestClass). Задаётся в описании
// маршрута (httpin.RateClass); операция без класса — дорогая (умолчание
// в безопасную сторону, раздел 2.11).
type Class int

// Классы операций.
const (
	// ClassExpensive — дорогая: предел организации в секунду и суточный
	// предел организации на эту операцию. Нулевое значение типа:
	// неклассифицированная операция дорогая.
	ClassExpensive Class = iota
	// ClassNormal — обычная: предел организации в секунду.
	ClassNormal
	// ClassAnonymous — без аутентификации или без организации субъекта
	// (вход BFF, восстановление доступа, регистрация организации, приём
	// приглашения): адрес и подсеть.
	ClassAnonymous
	// ClassExempt — вне прослойки: собственный периметр и пределы
	// (точка входа устройств, консоль поддержки, вебхуки провайдера).
	ClassExempt
)

// Classifier — класс операции по шаблону маршрута («GET /api/v1/…»).
type Classifier func(pattern string) Class

// Counter — счётчики (platform/ratelimit.Limiter).
type Counter interface {
	Take(ctx context.Context, keys ...prl.Key) (prl.Decision, error)
}

// PlanRate — пределы тарифа: запросов в секунду и дорогих операций в
// сутки (14-pricing-model.md, раздел 2; 10a/08, PlanLimits).
type PlanRate struct {
	PerSecond       int
	ExpensivePerDay int
}

// Plans — пределы по тарифам. Таблица полна: тариф без строки — отказ
// при запуске (New), а не нулевой предел во время работы (10a/08).
var Plans = map[tenantport.Plan]PlanRate{
	tenantport.PlanTrial:      {PerSecond: 50, ExpensivePerDay: 2},
	tenantport.PlanBasic:      {PerSecond: 100, ExpensivePerDay: 5},
	tenantport.PlanPro:        {PerSecond: 300, ExpensivePerDay: 20},
	tenantport.PlanEnterprise: {PerSecond: 300, ExpensivePerDay: 20},
}

// Пределы анонимных путей: 10 запросов в минуту на адрес (раздел 2.11) и
// втрое больше на подсеть — соотношение пределов восстановления доступа
// (10 с адреса и 30 с подсети).
var (
	anonPerAddress = prl.Limit{Max: 10, Window: time.Minute}
	anonPerSubnet  = prl.Limit{Max: 30, Window: time.Minute}
)

// Окна пределов организации.
const (
	secondWindow = time.Second
	dayWindow    = 24 * time.Hour
)

// Уровни — значения метки level метрик.
const (
	levelOrganization = "organization"
	levelUser         = "user"
	levelExpensive    = "expensive"
	levelAnonymous    = "anonymous"
)

// Deps — зависимости прослойки.
type Deps struct {
	Counter  Counter
	Classify Classifier
	// Replicas — ожидаемое число реплик Gateway (ratelimit.replicas).
	Replicas int
	Clock    clock.Clock
	// MeterProvider — nil: глобальный провайдер.
	MeterProvider metric.MeterProvider
	Logger        *slog.Logger
}

// Limiter — прослойка ограничения частоты (10a/08, Limiter).
type Limiter struct {
	counter  Counter
	classify Classifier
	local    *localCounter
	replicas int
	rejected metric.Int64Counter
	fallback metric.Int64Counter
	logger   *slog.Logger
}

// ErrIncompletePlans — у тарифа нет строки пределов.
var ErrIncompletePlans = errors.New("ratelimit: у тарифа нет пределов")

// New собирает прослойку.
func New(d Deps) (*Limiter, error) {
	for _, p := range []tenantport.Plan{tenantport.PlanTrial, tenantport.PlanBasic, tenantport.PlanPro,
		tenantport.PlanEnterprise} {
		if r, ok := Plans[p]; !ok || r.PerSecond < 1 || r.ExpensivePerDay < 1 {
			return nil, fmt.Errorf("%w: %s", ErrIncompletePlans, p)
		}
	}
	mp := d.MeterProvider
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	meter := mp.Meter("alveola/internal/gateway/app/ratelimit")
	rejected, err := meter.Int64Counter("alveola_gateway_ratelimit_rejected",
		metric.WithDescription("Запросы клиентского API, отклонённые ограничением частоты, по уровню"))
	if err != nil {
		return nil, err
	}
	fallback, err := meter.Int64Counter("alveola_gateway_ratelimit_fallback",
		metric.WithDescription("Решения ограничения частоты процессным счётчиком при отказе Redis"))
	if err != nil {
		return nil, err
	}
	replicas := max(d.Replicas, 1)
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Limiter{counter: d.Counter, classify: d.Classify, local: newLocalCounter(d.Clock), replicas: replicas,
		rejected: rejected, fallback: fallback, logger: logger}, nil
}

// Middleware — прослойка для маршрута: класс — по шаблону маршрута
// r.Pattern. Разрешённый запрос получает заголовки X-RateLimit-Limit,
// X-RateLimit-Remaining, X-RateLimit-Reset (раздел 2.11), отклонённый —
// 429 rate-limited с Retry-After через ProblemWriter (те же заголовки
// пишет отображение ошибок, problem.Mapper).
func (l *Limiter) Middleware(pw httpx.ProblemWriter) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			keys, level := l.keys(r)
			if len(keys) == 0 {
				next.ServeHTTP(w, r)
				return
			}
			d := l.take(r.Context(), keys)
			if !d.Allowed {
				l.rejected.Add(r.Context(), 1, metric.WithAttributes(attribute.String("level", levelOf(d, level))))
				pw.Write(w, r, apperr.Limited(apperr.RateLimit{Limit: d.Limit, Remaining: d.Remaining, ResetAt: d.ResetAt,
					RetryAfter: d.RetryAfter}, fmt.Errorf("ratelimit: превышен предел %s", d.Exceeded)))
				return
			}
			h := w.Header()
			h.Set("X-RateLimit-Limit", strconv.Itoa(d.Limit))
			h.Set("X-RateLimit-Remaining", strconv.Itoa(max(d.Remaining, 0)))
			h.Set("X-RateLimit-Reset", strconv.FormatInt((d.ResetAt.UnixMilli()+999)/1000, 10))
			next.ServeHTTP(w, r)
		})
	}
}

// keys — счётчики запроса r и уровень по умолчанию для метрики. Пусто —
// запрос прослойка не ограничивает: класс ClassExempt либо обычная или
// дорогая операция без субъекта (маршрут без аутентификации, не
// объявленный анонимным).
//
// Ключ обычной и дорогой операции — организация из контекста маршрута с
// {orgId}, а у маршрутов без организации (GET /me, выход, выгрузка и
// удаление своих данных) — пользователь из сессии или токена с отдельным
// префиксом ключа. Тарифа у такого запроса нет (тариф читает только
// контекст организации маршрута), поэтому пределы — наименьшего тарифа:
// без ключа пользователя суточный предел дорогой операции POST /me/export
// не действовал бы вовсе.
func (l *Limiter) keys(r *http.Request) ([]prl.Key, string) {
	class := l.classify(r.Pattern)
	switch class {
	case ClassExempt:
		return nil, ""
	case ClassAnonymous:
		addr, ok := httpx.ClientIPFromContext(r.Context())
		if !ok {
			return nil, ""
		}
		addr = addr.Unmap()
		return []prl.Key{
			{Name: "api:anon:addr:" + addr.String(), Limit: anonPerAddress},
			{Name: "api:anon:net:" + subnet(addr).String(), Limit: anonPerSubnet},
		}, levelAnonymous
	case ClassNormal, ClassExpensive:
	}
	var (
		rate      PlanRate
		perSecond string // ключ предела в секунду
		daily     string // начало ключа суточного предела дорогой операции
		level     string
	)
	if tc, ok := tenantctx.FromContext(r.Context()); ok {
		org := tc.TenantID.String()
		rate, perSecond, daily, level = Plans[tc.Plan], "api:org:"+org, "api:exp:"+org, levelOrganization
	} else if p, ok := authn.FromContext(r.Context()); ok && p.UserID != uuid.Nil {
		user := p.UserID.String()
		perSecond, daily, level = "api:user:"+user, "api:exp:user:"+user, levelUser
	} else {
		return nil, ""
	}
	if rate.PerSecond == 0 {
		rate = Plans[tenantport.PlanTrial] // неизвестный тариф или его нет — наименьшие пределы
	}
	keys := []prl.Key{{Name: perSecond, Limit: prl.Limit{Max: rate.PerSecond, Window: secondWindow}}}
	if class == ClassExpensive {
		keys = append(keys, prl.Key{Name: daily + ":" + operation(r.Pattern),
			Limit: prl.Limit{Max: rate.ExpensivePerDay, Window: dayWindow}})
	}
	return keys, level
}

// take — решение общим счётчиком; его отказ — процессным счётчиком с
// пределом, делённым на число реплик.
func (l *Limiter) take(ctx context.Context, keys []prl.Key) prl.Decision {
	d, err := l.counter.Take(ctx, keys...)
	if err == nil {
		return d
	}
	l.fallback.Add(ctx, 1)
	l.logger.WarnContext(ctx, "ограничение частоты: Redis недоступен — процессный счётчик реплики", "err", err)
	local := make([]prl.Key, len(keys))
	for i, k := range keys {
		k.Limit.Max = (k.Limit.Max + l.replicas - 1) / l.replicas
		local[i] = k
	}
	return l.local.take(local)
}

// levelOf — уровень исчерпанного предела для метрики.
func levelOf(d prl.Decision, level string) string {
	if strings.HasPrefix(d.Exceeded, "api:exp:") {
		return levelExpensive
	}
	return level
}

// operation — вид операции в ключе суточного предела: шаблон маршрута
// без пробела.
func operation(pattern string) string { return strings.ReplaceAll(pattern, " ", "") }

// subnet — подсеть адреса: /24 у IPv4, /64 у IPv6 (как у пределов
// восстановления доступа, R0.5.3).
func subnet(a netip.Addr) netip.Prefix {
	bits := 64
	if a.Is4() {
		bits = 24
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return netip.PrefixFrom(a, a.BitLen())
	}
	return p
}

// localCounter — процессные счётчики фиксированного окна на случай
// отказа Redis.
type localCounter struct {
	mu      sync.Mutex
	clock   clock.Clock
	windows map[string]*window
}

type window struct {
	count int
	reset time.Time
}

func newLocalCounter(clk clock.Clock) *localCounter {
	if clk == nil {
		clk = clock.System{}
	}
	return &localCounter{clock: clk, windows: map[string]*window{}}
}

// take — решение по всем ключам: отклонённая попытка не учитывается ни в
// одном (как у сценария Redis).
func (c *localCounter) take(keys []prl.Key) prl.Decision {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock.Now()
	for name, w := range c.windows {
		if !w.reset.After(now) {
			delete(c.windows, name)
		}
	}
	best := prl.Decision{Allowed: true, Remaining: -1}
	for _, k := range keys {
		w := c.windows[k.Name]
		if w == nil {
			w = &window{reset: now.Add(k.Limit.Window)}
		}
		if w.count >= k.Limit.Max {
			return prl.Decision{Allowed: false, Limit: k.Limit.Max, ResetAt: w.reset, RetryAfter: w.reset.Sub(now),
				Exceeded: k.Name}
		}
	}
	for _, k := range keys {
		w := c.windows[k.Name]
		if w == nil {
			w = &window{reset: now.Add(k.Limit.Window)}
			c.windows[k.Name] = w
		}
		w.count++
		if rem := k.Limit.Max - w.count; best.Remaining < 0 || rem < best.Remaining {
			best.Limit, best.Remaining, best.ResetAt = k.Limit.Max, rem, w.reset
		}
	}
	return best
}
