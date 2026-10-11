// Package claim — ограничение неуспешных попыток привязки устройства
// (C4 L4 10f/07-attempt-limiter.puml, Attempt Limiter; FR-14a; US-305).
//
// Попытка учитывается ДО проверки кода и фиксируется отдельно от
// транзакции привязки (reserveBeforeCheckRule): при неверном коде
// привязка откатывается, а инкремент в той же транзакции откатился бы
// вместе с ней — и перебор не ограничивался бы ничем, хотя тест
// «шестая попытка отклонена» проходил бы. Поэтому:
//
//   - измерение «устройство» — счётчик devices.device_claims
//     (failed_attempts, locked_until; 06-data-contracts.md, раздел 4.1),
//     увеличиваемый одним запросом в отдельной фиксируемой транзакции под
//     ролью alveola_binder;
//   - измерения «пользователь», «организация» и «адрес» — счётчики общего
//     механизма ограничения частоты в Redis (platform/ratelimit),
//     фиксируемые самим Redis.
//
// Сработавшего одного измерения достаточно (multiDimensionRule):
// счётчик по устройству не ловит «веерный» перебор одного кода по многим
// устройствам, его ловят пользователь, организация и адрес. Предел — не
// более 5 неудач подряд по каждому измерению (FR-14a), блокировка
// снимается по времени, через 15 минут (timedLockRule), и успешная
// проверка кода обнуляет счёт. Отказ из-за блокировки клиенту отвечается
// так же, как несуществующее устройство (uniformResponseRule) — это
// забота Binding Manager.
package claim

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
)

// Пределы FR-14a и C4 L4 10f/07 (Limits): не более 5 неуспешных попыток
// подряд по каждому измерению, блокировка — 15 минут. Окно счёта у
// измерений в Redis — те же 15 минут от первой неудачи: неудачи реже
// одной в три минуты блокировки не вызывают, а перебор при коде из 10
// символов base32 (≈ 10¹⁵ значений) по-прежнему длиннее жизни
// устройства.
const (
	MaxAttempts  = 5
	LockDuration = 15 * time.Minute
)

// limit — предел измерений в Redis.
var limit = ratelimit.Limit{Max: MaxAttempts, Window: LockDuration, Lockout: LockDuration}

// Attempt — попытка привязки: четыре измерения ограничения.
type Attempt struct {
	Serial   string
	TenantID uuid.UUID
	// UserID — выполняющий привязку; uuid.Nil — неизвестен (служебный
	// вызов без пользователя), измерение не применяется.
	UserID uuid.UUID
	// Addr — адрес обратившегося; нулевой — неизвестен.
	Addr netip.Addr
}

// Decision — итог Reserve.
type Decision struct {
	Allowed bool
	// Dimension — сработавшее измерение (device, user, tenant, address):
	// только для журнала и метрик, клиенту не возвращается.
	Dimension string
}

// Store — счётчик попыток по устройству (исходящий порт; реализация —
// internal/device/identity/adapter/repo.DeviceRepo).
type Store interface {
	// ReserveAttempt учитывает попытку для непривязанного устройства с
	// серийным номером serial одним запросом и сообщает, было ли оно
	// заблокировано ДО неё. Счётчик достигает maxAttempts — блокировка до
	// lockUntil; истёкшая блокировка снимается, и счёт начинается
	// заново. Устройства нет — locked = false: защищать нечего.
	ReserveAttempt(ctx context.Context, tx pgx.Tx, serial string, now, lockUntil time.Time, maxAttempts int) (locked bool, err error)
	// ResetAttempts обнуляет счётчик и блокировку устройства.
	ResetAttempts(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) error
}

// Counters — счётчики измерений в Redis (platform/ratelimit.Limiter).
type Counters interface {
	Take(ctx context.Context, keys ...ratelimit.Key) (ratelimit.Decision, error)
	Reset(ctx context.Context, names ...string) error
}

// Limiter — ограничитель попыток привязки.
type Limiter struct {
	pool     *pg.Pool
	store    Store
	counters Counters
	clock    clock.Clock
	logger   *slog.Logger
}

// New возвращает ограничитель.
func New(pool *pg.Pool, store Store, counters Counters, clk clock.Clock, logger *slog.Logger) *Limiter {
	if logger == nil {
		logger = slog.Default()
	}
	return &Limiter{pool: pool, store: store, counters: counters, clock: clk, logger: logger}
}

// ResetTenant снимает блокировку попыток привязки по измерению
// «организация» (решение поддержки, R1.4.4; 10f/07, timedLockRule:
// «ручное снятие — дополнительная возможность для законного владельца»).
// Измерения «пользователь» и «адрес» снимаются по времени: сотрудник их
// значений не знает.
func (l *Limiter) ResetTenant(ctx context.Context, tenantID uuid.UUID) error {
	if err := l.counters.Reset(ctx, "claim:tenant:"+tenantID.String()); err != nil {
		return fmt.Errorf("привязка устройства: снятие блокировки попыток организации: %w", err)
	}
	return nil
}

// keys — ключи измерений попытки в Redis.
func keys(a Attempt) []ratelimit.Key {
	ks := []ratelimit.Key{{Name: "claim:tenant:" + a.TenantID.String(), Limit: limit}}
	if a.UserID != uuid.Nil {
		ks = append(ks, ratelimit.Key{Name: "claim:user:" + a.UserID.String(), Limit: limit})
	}
	if addr, ok := AddressKey(a.Addr); ok {
		ks = append(ks, ratelimit.Key{Name: "claim:address:" + addr, Limit: limit})
	}
	return ks
}

// dimension — измерение по имени ключа («claim:user:…» → user).
func dimension(name string) string {
	for _, d := range []string{"tenant", "user", "address"} {
		if len(name) > len("claim:"+d+":") && name[:len("claim:"+d+":")] == "claim:"+d+":" {
			return d
		}
	}
	return name
}

// AddressKey — значение измерения «адрес»: адрес IPv4 целиком, у IPv6 —
// сеть /64 (её получает один абонент, и смена адреса внутри неё ничего
// не стоит перебирающему). Нулевой адрес — измерения нет.
func AddressKey(a netip.Addr) (string, bool) {
	if !a.IsValid() {
		return "", false
	}
	a = a.Unmap()
	if a.Is6() {
		p, err := a.Prefix(64)
		if err != nil {
			return "", false
		}
		return p.String(), true
	}
	return a.String(), true
}

// Reserve учитывает попытку ДО проверки кода. Отказ — хотя бы одно
// измерение заблокировано. Ошибка — недоступна база (счётчик
// устройства): без него попытку не проверяют.
//
// Недоступность Redis — не отказ (13a-technology-stack.md, раздел 11.5:
// счётчики частоты — «fail-open, но с алертом»): попытка проверяется с
// измерением «устройство», а в журнал — предупреждение.
func (l *Limiter) Reserve(ctx context.Context, a Attempt) (Decision, error) {
	d, err := l.counters.Take(ctx, keys(a)...)
	switch {
	case err != nil:
		l.logger.WarnContext(ctx, "привязка устройства: счётчики попыток недоступны, проверка без них", "err", err)
	case !d.Allowed:
		l.logger.InfoContext(ctx, "привязка устройства: попытки заблокированы",
			"dimension", dimension(d.Exceeded), "tenant_id", a.TenantID, "retry_after", d.RetryAfter.String())
		return Decision{Dimension: dimension(d.Exceeded)}, nil
	}
	now := l.clock.Now()
	var locked bool
	// И-1 tenant-isolation.md: счётчик попыток непривязанного устройства —
	// в ОТДЕЛЬНОЙ фиксируемой транзакции, а не в транзакции привязки.
	err = l.pool.InSystemTenantTx(ctx, pg.RoleBinder, a.TenantID, func(tx pgx.Tx) (err error) {
		locked, err = l.store.ReserveAttempt(ctx, tx, a.Serial, now, now.Add(LockDuration), MaxAttempts)
		return err
	})
	if err != nil {
		return Decision{}, fmt.Errorf("device: счётчик попыток привязки: %w", err)
	}
	if locked {
		l.logger.InfoContext(ctx, "привязка устройства: попытки заблокированы", "dimension", "device", "tenant_id", a.TenantID)
		return Decision{Dimension: "device"}, nil
	}
	return Decision{Allowed: true}, nil
}

// Verified — код попытки верен: счёт неудач всех измерений обнуляется
// («не более 5 подряд»). Вызывается после транзакции привязки — и при
// её успехе, и при отказе по пределу тарифа: код верен в обоих случаях.
// Ошибки не возвращаются — только журнал: привязка уже состоялась либо
// отказ уже определён, а несброшенный счётчик лишь раньше заблокирует
// следующую неудачу.
func (l *Limiter) Verified(ctx context.Context, a Attempt, deviceID uuid.UUID) {
	names := make([]string, 0, 3)
	for _, k := range keys(a) {
		names = append(names, k.Name)
	}
	if err := l.counters.Reset(ctx, names...); err != nil {
		l.logger.WarnContext(ctx, "привязка устройства: сброс счётчиков попыток", "err", err)
	}
	// И-1 tenant-isolation.md: сброс счётчика попыток устройства.
	err := l.pool.InSystemTenantTx(ctx, pg.RoleBinder, a.TenantID, func(tx pgx.Tx) error {
		return l.store.ResetAttempts(ctx, tx, deviceID)
	})
	if err != nil {
		l.logger.WarnContext(ctx, "привязка устройства: сброс счётчика попыток устройства", "err", err)
	}
}
