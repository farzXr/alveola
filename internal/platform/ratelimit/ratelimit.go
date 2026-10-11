package ratelimit

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"alveola/internal/platform/clock"
)

// Limit — предел: не больше Max попыток в окне Window. Окно начинается с
// первой попытки после предыдущего окна (фиксированное окно от первой
// попытки). Lockout > 0 — блокировка по времени (FR-14a): попытка,
// которой счётчик достиг Max, ещё разрешена, но с неё на Lockout
// отклоняются все следующие, и по истечении блокировки счёт начинается
// заново. Lockout = 0 — сверх Max в окне отклоняется до конца окна.
type Limit struct {
	Max     int
	Window  time.Duration
	Lockout time.Duration
}

// Key — счётчик: имя «область:значение» («claim:user:<uuid>») и предел.
// Значение, относящееся к персональным данным (адрес почты), в имя
// попадает только хешем: имена ключей видны в Redis и в его снимках.
type Key struct {
	Name  string
	Limit Limit
}

// Decision — итог попытки.
type Decision struct {
	// Allowed — попытка разрешена и учтена всеми ключами.
	Allowed bool
	// Limit, Remaining, ResetAt — предел, остаток и момент сброса самого
	// строгого ключа: значения заголовков X-RateLimit-Limit,
	// X-RateLimit-Remaining, X-RateLimit-Reset (контракт, ответ
	// TooManyRequests).
	Limit     int
	Remaining int
	ResetAt   time.Time
	// RetryAfter — через сколько повторить отклонённую попытку (Retry-After);
	// у разрешённой — 0.
	RetryAfter time.Duration
	// Exceeded — имя ключа, исчерпавшего предел. Только для журнала и
	// метрик: клиенту не сообщается (10f/07, Decision.Dimension).
	Exceeded string
}

// ErrNoKeys — Take без ключей.
var ErrNoKeys = errors.New("ratelimit: не задано ни одного ключа")

// prefix — пространство имён ключей ограничителя в Redis.
const prefix = "ratelimit:"

//go:embed take.lua
var takeSource string

// take — счёт попытки по всем ключам одним сценарием на стороне Redis:
// чтение, решение и запись атомарны (10a/08, RedisBucket: реализация в
// нескольких командах даёт гонку между репликами). Ключи — в одном узле:
// Redis работает в режиме Sentinel, а не Cluster (13a, раздел 11.5).
var take = redis.NewScript(takeSource)

// Limiter — ограничитель частоты на Redis (13a-technology-stack.md,
// раздел 11.3): один механизм для всех уровней прикладного кода —
// попытки привязки устройства по устройству, пользователю, организации и
// адресу (FR-14a, R0.5.3), анонимные вызовы по адресу и подсети
// (восстановление доступа, R0.5.3), далее — операции с собственной
// стоимостью по организации. Время — из clock.Clock: окна и блокировки
// хранятся моментами, а не сроком жизни ключа, и тесты сдвигают их
// поддельными часами.
type Limiter struct {
	rdb   redis.UniversalClient
	clock clock.Clock
}

// New возвращает ограничитель.
func New(rdb redis.UniversalClient, clk clock.Clock) *Limiter {
	return &Limiter{rdb: rdb, clock: clk}
}

// Take учитывает попытку во всех ключах сразу. Если хотя бы один ключ
// заблокирован или исчерпан, попытка отклоняется и не учитывается ни в
// одном: отклонённая попытка проверки не проходит, и её нечем считать.
//
// Ошибка — недоступность Redis. Политика при отказе — у вызывающего
// (13a, раздел 11.5: для счётчиков частоты — «fail-open, но с
// алертом»): ограничитель не решает за него, пропускать ли.
func (l *Limiter) Take(ctx context.Context, keys ...Key) (Decision, error) {
	if len(keys) == 0 {
		return Decision{}, ErrNoKeys
	}
	now := l.clock.Now()
	names := make([]string, len(keys))
	args := make([]any, 0, 1+3*len(keys))
	args = append(args, now.UnixMilli())
	for i, k := range keys {
		if k.Limit.Max < 1 || k.Limit.Window <= 0 || k.Limit.Lockout < 0 {
			return Decision{}, fmt.Errorf("ratelimit: неверный предел ключа %q", k.Name)
		}
		names[i] = prefix + k.Name
		args = append(args, k.Limit.Max, k.Limit.Window.Milliseconds(), k.Limit.Lockout.Milliseconds())
	}
	res, err := take.Run(ctx, l.rdb, names, args...).Int64Slice()
	if err != nil {
		return Decision{}, fmt.Errorf("ratelimit: счёт попытки: %w", err)
	}
	if len(res) != 4 || res[1] < 1 || int(res[1]) > len(keys) {
		return Decision{}, fmt.Errorf("ratelimit: неожиданный ответ сценария %v", res)
	}
	k := keys[res[1]-1]
	d := Decision{
		Allowed:   res[0] == 1,
		Limit:     k.Limit.Max,
		Remaining: int(res[2]),
		ResetAt:   time.UnixMilli(res[3]).UTC(),
	}
	if !d.Allowed {
		d.RetryAfter = d.ResetAt.Sub(now)
		d.Exceeded = k.Name
	}
	return d, nil
}

// Reset обнуляет счётчики names: например, после успешной попытки, когда
// предел — «не больше N неудач подряд» (FR-14a).
func (l *Limiter) Reset(ctx context.Context, names ...string) error {
	if len(names) == 0 {
		return nil
	}
	keys := make([]string, len(names))
	for i, n := range names {
		keys[i] = prefix + n
	}
	if err := l.rdb.Del(ctx, keys...).Err(); err != nil {
		return fmt.Errorf("ratelimit: сброс счётчиков: %w", err)
	}
	return nil
}
