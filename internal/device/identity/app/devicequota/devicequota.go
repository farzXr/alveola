// Package devicequota — предел устройств тарифа (FR-15; пробный период —
// 5 устройств, FR-42): проверка в транзакции, которая привязывает
// устройство, — привязки по коду (app/binding, R0.5.2) и служебной
// регистрации тестового контура (app/registry, R0.3.2). Предел отдаёт
// Tenant Management (GetPlanLimits), занятое считает владелец устройств
// (решение Р-11).
package devicequota

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/domain"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/pg"
)

// Counter — число привязанных устройств организации контекста
// транзакции (DeviceRepo.CountBound).
type Counter interface {
	CountBound(ctx context.Context, tx pgx.Tx) (int, error)
}

// Resource — ресурс предела в ответе 429 (перечень схемы QuotaProblem
// контракта: devices, users, sites).
const Resource = "devices"

// lockKey — ключ консультативной блокировки предела устройств
// организации: старшие 8 байт её идентификатора. Один ключ на привязку
// и регистрацию: иначе они не исключали бы друг друга.
func lockKey(tenantID uuid.UUID) int64 {
	return int64(binary.BigEndian.Uint64(tenantID[:8])) // #nosec G115 -- ключ блокировки, переполнение безразлично
}

// Check блокирует предел устройств организации tenantID до конца
// транзакции tx и сверяет занятое с пределом limit. Консультативная
// блокировка делает «посчитать и привязать» атомарным: две параллельные
// привязки в пределах квоты каждая вместе её не превышают
// (device_identity.proto, BindDevice). Исчерпан — Exceeded. Возвращает
// занятое до привязки: по нему вызывающий решает, перевела ли привязка
// занятое через порог предупреждения (R1.6.5).
func Check(ctx context.Context, tx pgx.Tx, c Counter, tenantID uuid.UUID, limit int32) (int32, error) {
	if err := pg.AdvisoryXactLock(ctx, tx, lockKey(tenantID)); err != nil {
		return 0, err
	}
	n, err := c.CountBound(ctx, tx)
	if err != nil {
		return 0, err
	}
	if n >= int(limit) {
		return 0, Exceeded(n, limit)
	}
	return int32(n), nil // #nosec G115 -- меньше предела int32
}

// Exceeded — отказ по исчерпанному пределу: 429 quota-exceeded с полем
// quota ответа (ресурс, занято, предел) и пояснением для человека
// (FR-11a: «с указанием текущего и предельного значения»), а не 409:
// исчерпанная квота другими данными не разрешается (C4 L4
// 10f/08-binding-manager.puml, quotaTiming). Причина оборачивает
// domain.ErrDeviceLimit.
func Exceeded(current int, limit int32) error {
	cur := int32(min(current, 1<<31-1)) // #nosec G115 -- ограничено сверху
	return apperr.OverQuota(apperr.Quota{Resource: Resource, Current: cur, Limit: limit},
		fmt.Errorf("%w: предел тарифа — %d", domain.ErrDeviceLimit, limit),
		fmt.Sprintf("Достигнут предел тарифа по числу устройств: занято %d из %d. "+
			"Чтобы добавить ещё, перейдите на тариф выше или отвяжите устройство.", cur, limit))
}
