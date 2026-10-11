package cache

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"alveola/internal/platform/msgbus"
	"alveola/internal/telemetry/ingestion/app/validate"
)

// Сроки записей кэша разрешения (C4 L4 10b/04-validation-cache.puml).
const (
	// NegativeTTL — срок отрицательного результата: короче положительного,
	// чтобы только что привязанное устройство не ждало минуту, и всё же
	// защищает реестр от потока сообщений сломанной прошивки
	// (negativeCacheRule).
	NegativeTTL = 10 * time.Second
	// TombstoneTTL — срок маркера инвалидации: не меньше срока
	// положительной записи (60 с, 06-data-contracts.md, раздел 2.2), иначе
	// результат, прочитанный до смены привязки, мог бы записаться после
	// истечения маркера.
	TombstoneTTL = time.Minute
)

var (
	//go:embed put.lua
	putSource string
	//go:embed invalidate.lua
	invalidateSource string

	putScript        = redis.NewScript(putSource)
	invalidateScript = redis.NewScript(invalidateSource)
)

// Resolutions — кэш разрешения device_id → организация в Redis (10b/04;
// 13a, раздел 11.5: владелец — Ingestion, потеря данных безвредна).
// Реализует validate.Cache.
//
// Отличия от 10b/04, принятые на R0–R1:
//
//   - Один уровень (Redis), без процессного кэша на 5 с. Инвалидация
//     обязана доходить до обоих уровней на КАЖДОЙ реплике (10b/04, note
//     TieredCache), а внутренняя шина R0–R1 доставляет событие
//     device.binding.changed одному обработчику потребителя на весь
//     кластер — процессный кэш остальных реплик принимал бы показания
//     отвязанного устройства до 5 с. Рассылка каждой реплике появится с
//     Kafka (R2, группа на реплику, 10b/05).
//   - Ключ — ingestion:resolve:{device_id}, без организации: при чтении
//     организация неизвестна (её и ищут). Защиту, ради которой 10b/04
//     вводит организацию в ключ (запись прежней организации не читается
//     как запись новой), даёт номер привязки: смена организации
//     увеличивает его, и запись с меньшим номером в кэш не принимается.
//   - Запись принимается при номере НЕ МЕНЬШЕ сохранённого (10b/04:
//     «больше»): номер привязки меняется в той же транзакции, что и
//     привязка, поэтому прочитанный с тем же номером результат описывает
//     то же состояние привязки. Строгое «больше» не давало бы записать
//     результат после маркера инвалидации с тем же номером, и до
//     истечения маркера каждое сообщение шло бы в реестр.
type Resolutions struct {
	rdb redis.UniversalClient
}

var _ validate.Cache = (*Resolutions)(nil)

// NewResolutions возвращает кэш поверх клиента Redis.
func NewResolutions(rdb redis.UniversalClient) *Resolutions { return &Resolutions{rdb: rdb} }

func resolutionKey(id uuid.UUID) string { return "ingestion:resolve:" + id.String() }

// Get возвращает разрешение устройства. Маркер инвалидации и отсутствие
// записи — промах.
func (r *Resolutions) Get(ctx context.Context, id uuid.UUID) (validate.Resolution, bool, error) {
	h, err := r.rdb.HGetAll(ctx, resolutionKey(id)).Result()
	if err != nil {
		return validate.Resolution{}, false, fmt.Errorf("ingestion: кэш разрешения: %w", err)
	}
	if len(h) == 0 || h["tomb"] == "1" {
		return validate.Resolution{}, false, nil
	}
	res, err := decode(h)
	if err != nil {
		// Запись другой версии формата — промах, а не отказ приёма.
		return validate.Resolution{}, false, nil //nolint:nilerr // см. комментарий
	}
	return res, true, nil
}

// Put записывает разрешение на срок: положительное — на res.CacheTTL
// (срок задаёт владелец данных, 10f/10), отрицательное — на NegativeTTL.
// false — запись отвергнута: в кэше более поздний номер привязки.
func (r *Resolutions) Put(ctx context.Context, id uuid.UUID, res validate.Resolution) (bool, error) {
	ttl := res.CacheTTL
	if !res.Valid {
		ttl = min(ttl, NegativeTTL)
	}
	if ttl <= 0 {
		return false, nil
	}
	valid := "0"
	if res.Valid {
		valid = "1"
	}
	n, err := putScript.Run(ctx, r.rdb, []string{resolutionKey(id)},
		res.BindingGeneration, ttl.Milliseconds(), valid, uuidOrEmpty(res.TenantID), uuidOrEmpty(res.SiteID),
		res.Room, res.RetentionDays, string(res.Failure)).Int()
	if err != nil {
		return false, fmt.Errorf("ingestion: запись кэша разрешения: %w", err)
	}
	return n == 1, nil
}

// Invalidate заменяет запись устройства маркером с номером привязки
// generation (событие device.binding.changed). false — в кэше уже более
// поздняя запись.
func (r *Resolutions) Invalidate(ctx context.Context, id uuid.UUID, generation int64) (bool, error) {
	n, err := invalidateScript.Run(ctx, r.rdb, []string{resolutionKey(id)}, generation, TombstoneTTL.Milliseconds()).Int()
	if err != nil {
		return false, fmt.Errorf("ingestion: инвалидация кэша разрешения: %w", err)
	}
	return n == 1, nil
}

var errFormat = errors.New("ingestion: запись кэша разрешения неизвестного формата")

func decode(h map[string]string) (validate.Resolution, error) {
	gen, err := strconv.ParseInt(h["g"], 10, 64)
	if err != nil {
		return validate.Resolution{}, errFormat
	}
	ret, err := strconv.ParseInt(h["ret"], 10, 32)
	if err != nil {
		return validate.Resolution{}, errFormat
	}
	res := validate.Resolution{
		Valid:             h["valid"] == "1",
		Room:              h["room"],
		RetentionDays:     int32(ret),
		BindingGeneration: gen,
		Failure:           msgbus.FailureClass(h["fail"]),
	}
	if res.TenantID, err = uuidOrNil(h["tenant"]); err != nil {
		return validate.Resolution{}, errFormat
	}
	if res.SiteID, err = uuidOrNil(h["site"]); err != nil {
		return validate.Resolution{}, errFormat
	}
	return res, nil
}

func uuidOrEmpty(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

func uuidOrNil(s string) (uuid.UUID, error) {
	if s == "" {
		return uuid.Nil, nil
	}
	return uuid.Parse(s)
}
