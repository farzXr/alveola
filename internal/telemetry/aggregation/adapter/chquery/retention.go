package chquery

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"

	"alveola/internal/telemetry/aggregation/app/lifecycle"
)

var _ lifecycle.Store = (*Reader)(nil)

// retentionTables — три уровня разрешения: срок хранения строки хранится
// в каждом (06-data-contracts.md, раздел 4.4: «у агрегатов есть
// собственный TTL»), и смена тарифа обязана дойти до всех трёх — иначе
// агрегаты пережили бы показания или исчезли раньше них.
//
// Подсчёт строк — по распределённым таблицам (*_dist), мутации — по
// локальным на всех узлах кластера (ON CLUSTER, R2.1.3): мутацию
// распределённая таблица не принимает, а мутация локальной таблицы без
// ON CLUSTER изменила бы один шард. Реплицируемую таблицу ClickHouse
// мутирует одной репликой шарда, остальные получают мутацию репликацией.
var retentionTables = []string{"readings", "readings_hourly", "readings_daily"}

// onCluster — кластер мутаций: тот же, что в миграциях
// (chmigrations.Cluster; пакет миграций адаптер не импортирует).
const onCluster = " ON CLUSTER alveola"

// ddlExecutionTime — предел запроса ON CLUSTER: умолчание ожидания
// распределённого DDL ClickHouse (distributed_ddl_task_timeout, 180 с).
const ddlExecutionTime = 3 * time.Minute

// UpdateRetention — Cleaner решения Р-7 (06, раздел 4.4, «Смена тарифа
// или переопределение срока»): ALTER TABLE … UPDATE retention_days = ?
// WHERE tenant_id = ?, затем ALTER TABLE … MATERIALIZE TTL — по всем трём
// таблицам.
//
//   - Предикат по организации — в каждой команде (изоляция в ClickHouse
//     держится на дисциплине запроса, 10i README).
//   - Условие retention_days != ? — повтор (сага, повтор события) не
//     переписывает уже обновлённые строки.
//   - Обе команды — мутации ClickHouse: асинхронны (mutations_sync = 0) и
//     применяются по порядку создания, поэтому пересчёт времени жизни
//     видит уже новый срок. На пять лет данных операция не укладывается
//     в вызов (aggregation.proto, UpdateRetentionResponse).
//   - Если менять нечего ни в одной из таблиц, мутации не создаются:
//     каждая мутация переписывает части таблицы, а событие смены статуса
//     организации приходит и без смены срока (Trial → PENDING_PAYMENT).
//
// Пересчёт времени жизни — по всей таблице, а не IN PARTITION, как в 06:
// на R0–R1 объём данных — единицы гигабайт, а перечень партиций с
// данными организации пришлось бы получать отдельным запросом.
func (r *Reader) UpdateRetention(ctx context.Context, tenantID uuid.UUID, days uint16) (int64, bool, error) {
	if tenantID == uuid.Nil {
		return 0, false, fmt.Errorf("chquery: смена срока хранения без организации")
	}
	// Подсчёт — с пределом запросов дашборда, мутации ON CLUSTER — с
	// пределом распределённого DDL: запрос ждёт, пока каждый узел возьмёт
	// задание из очереди, а очередь узла выполняет задания по одному.
	mutate := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": int(ddlExecutionTime.Seconds()),
	}))
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": int(maxExecutionTime.Seconds()),
	}))
	var readings uint64
	pending := false
	for _, table := range retentionTables {
		var n uint64
		// Имя таблицы — из постоянного перечня, значения — параметрами.
		if err := r.conn.QueryRow(ctx, "SELECT count() FROM "+table+"_dist WHERE tenant_id = ? AND retention_days != ?",
			tenantID, days).Scan(&n); err != nil {
			return 0, false, fmt.Errorf("chquery: строки %s со сроком хранения: %w", table, err)
		}
		if table == "readings" {
			readings = n
		}
		pending = pending || n > 0
	}
	if !pending {
		return 0, false, nil
	}
	for _, table := range retentionTables {
		if err := r.conn.Exec(mutate, "ALTER TABLE "+table+onCluster+" UPDATE retention_days = ? WHERE tenant_id = ? AND retention_days != ?",
			days, tenantID, days); err != nil {
			return 0, false, fmt.Errorf("chquery: срок хранения %s: %w", table, err)
		}
	}
	for _, table := range retentionTables {
		if err := r.conn.Exec(mutate, "ALTER TABLE "+table+onCluster+" MATERIALIZE TTL"); err != nil {
			return 0, false, fmt.Errorf("chquery: пересчёт времени жизни %s: %w", table, err)
		}
	}
	return int64(readings), true, nil // #nosec G115 -- число строк одной организации далеко от предела int64
}

// PurgeTenant — удаление данных организации (FR-47; 06-data-contracts.md,
// раздел 4.4): DELETE FROM … WHERE tenant_id = ? по показаниям и обоим
// уровням агрегатов. Удаление «лёгкое» (lightweight delete): строки
// помечаются удалёнными сразу и не видны запросам, физически исчезают при
// слиянии частей — срок исполнения заявки (30 дней) это вмещает с запасом.
// Синхронное (lightweight_deletes_sync = 2): ответ — после пометки на
// всех частях, и подсчёт после него даёт ноль; ON CLUSTER ждёт выполнения
// на всех узлах (distributed_ddl_task_timeout). Повтор — без строк и без
// мутаций.
func (r *Reader) PurgeTenant(ctx context.Context, tenantID uuid.UUID) (readings, hourly, daily int64, err error) {
	if tenantID == uuid.Nil {
		return 0, 0, 0, fmt.Errorf("chquery: удаление без организации")
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time":       int(exportExecutionTime.Seconds()),
		"lightweight_deletes_sync": 2,
	}))
	counts := make([]int64, len(retentionTables))
	for i, table := range retentionTables {
		var n uint64
		// Имя таблицы — из постоянного перечня, организация — параметром.
		if err := r.conn.QueryRow(ctx, "SELECT count() FROM "+table+"_dist WHERE tenant_id = ?", tenantID).Scan(&n); err != nil {
			return 0, 0, 0, fmt.Errorf("chquery: строки %s организации: %w", table, err)
		}
		counts[i] = int64(n) // #nosec G115 -- число строк одной организации далеко от предела int64
		if n == 0 {
			continue
		}
		if err := r.conn.Exec(ctx, "DELETE FROM "+table+onCluster+" WHERE tenant_id = ?", tenantID); err != nil {
			return 0, 0, 0, fmt.Errorf("chquery: удаление строк %s организации: %w", table, err)
		}
	}
	return counts[0], counts[1], counts[2], nil
}
