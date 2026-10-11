// Package cache — состояние конвейера приёма в Redis, общее для реплик
// приложения (13a-technology-stack.md, раздел 11.5: роль «кэш разрешения
// device_id → tenant_id», владелец — Ingestion). Потеря данных Redis
// безвредна: всё здесь перечитывается из источника истины или
// начинается заново.
package cache

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"alveola/internal/telemetry/ingestion/app/pipeline"
)

// UnknownWindow — окно подавления повторов DEVICE_UNKNOWN: «одно
// сообщение в час» на устройство (06-data-contracts.md, раздел 3.8).
const UnknownWindow = time.Hour

// UnknownDevices — окно подавления повторов DEVICE_UNKNOWN в Redis
// (реализует pipeline.UnknownDevices). Окно общее для реплик: при двух
// репликах и общей подписке сообщения устройства обрабатывает одна
// реплика, но после её перезапуска — другая, и процессная память
// подавление бы теряла.
type UnknownDevices struct {
	rdb    redis.UniversalClient
	window time.Duration
	logger *slog.Logger
}

var _ pipeline.UnknownDevices = (*UnknownDevices)(nil)

// NewUnknownDevices возвращает подавление поверх клиента Redis.
func NewUnknownDevices(rdb redis.UniversalClient, logger *slog.Logger) *UnknownDevices {
	if logger == nil {
		logger = slog.Default()
	}
	return &UnknownDevices{rdb: rdb, window: UnknownWindow, logger: logger}
}

// unknownKey — ключ окна устройства. Префикс модуля: Redis общий у
// Gateway, Device Runtime и конвейера приёма.
func unknownKey(id uuid.UUID) string { return "ingestion:unknown:" + id.String() }

// First открывает окно устройства, если его нет (SET NX с истечением —
// одна атомарная команда: две реплики не откроют окно дважды). Отказ
// Redis — true с записью в журнал: лишнее сообщение в очереди
// неразобранных безвредно, а потеря сведений о постороннем устройстве —
// нет (13a, раздел 11.5: при отказе Redis — деградация, а не отказ).
func (u *UnknownDevices) First(ctx context.Context, id uuid.UUID) bool {
	ok, err := u.rdb.SetNX(ctx, unknownKey(id), 1, u.window).Result()
	if err != nil {
		u.logger.WarnContext(ctx, "приём телеметрии: подавление повторов неизвестного устройства недоступно",
			"device_id", id, "err", err)
		return true
	}
	return ok
}
