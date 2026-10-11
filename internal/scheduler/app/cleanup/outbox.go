// Package cleanup — удаление опубликованных записей исходящих таблиц
// модулей (сверка R0.10.6, G6-04; C4 L4 10e/05-outbox-writer.puml:
// «очистка старых записей — отдельное задание Scheduler»; 10k/03,
// outbox-cleanup).
//
// Опубликованная запись нужна только для разбора инцидентов: событие уже
// доставлено подписчикам (platform.bus_deliveries), отношение — перенесено
// в движок авторизации. Бессрочное хранение противоречит минимизации
// (152-ФЗ, ст. 5): тело события notifications.requested письма-приглашения
// содержит открытый адрес приглашённого (08-threat-model, раздел 5.2,
// «Копии адреса вне колонок»), и уничтожение данных субъекта (FR-48a)
// без очистки было бы неполным.
package cleanup

import (
	"context"
	"fmt"
	"time"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/outbox"
	"alveola/internal/scheduler/domain"
)

// OutboxRetention — срок хранения опубликованной записи: столько же,
// сколько журнал доставок шины (platform.bus_deliveries, 7 суток): разбор
// инцидента опирается на пару «запись — доставка», и запись без доставки
// уже ничего не объясняет.
const OutboxRetention = 7 * 24 * time.Hour

// BatchSize — записей за одно удаление: короткие транзакции не держат
// блокировки строк и версии, пока идёт уборка таблицы с миллионами
// записей (ingestion.outbox — по записи на показание).
const BatchSize = 5000

// OutboxTables — исходящие таблицы модулей (06-data-contracts.md, раздел
// 4.2). Новая исходящая таблица добавляется сюда — иначе она растёт
// бессрочно.
var OutboxTables = []outbox.Table{"tenants", "devices", "rules", "ingestion", "runtime"}

// Purger — удаление опубликованных записей одной таблицы
// (adapter/repo.OutboxPurger, строка И-12 реестра служебных доступов).
type Purger interface {
	// DeletePublished удаляет не больше limit записей таблицы t,
	// опубликованных раньше before, и возвращает число удалённых.
	DeletePublished(ctx context.Context, t outbox.Table, before time.Time, limit int) (int64, error)
}

// Service — задание очистки.
type Service struct {
	purger Purger
	tables []outbox.Table
	clock  clock.Clock
}

// New — очистка таблиц tables (nil — OutboxTables).
func New(purger Purger, tables []outbox.Table, clk clock.Clock) *Service {
	if tables == nil {
		tables = OutboxTables
	}
	return &Service{purger: purger, tables: tables, clock: clk}
}

// Run удаляет записи, опубликованные раньше, чем OutboxRetention назад, во
// всех таблицах пакетами до исчерпания. Идемпотентно по горизонту
// (10k/02, idempotencyRule): повтор после отказа удаляет то же самое.
// Неопубликованные записи не удаляются никогда — их ещё ждёт публикатор.
func (s *Service) Run(ctx context.Context) (domain.Stats, error) {
	before := s.clock.Now().Add(-OutboxRetention)
	var stats domain.Stats
	for _, t := range s.tables {
		for {
			n, err := s.purger.DeletePublished(ctx, t, before, BatchSize)
			if err != nil {
				return stats, fmt.Errorf("scheduler: очистка %s: %w", t, err)
			}
			stats.Items += n
			if n < BatchSize {
				break
			}
			if err := ctx.Err(); err != nil {
				return stats, err
			}
		}
	}
	return stats, nil
}
