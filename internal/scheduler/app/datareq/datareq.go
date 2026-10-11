// Package datareq — исполнение заявок организации на выгрузку и удаление
// данных (C4 L4 10k/07-data-request-executor.puml, 10k/08-deadline-monitor.puml;
// FR-46, FR-47, FR-48, NFR-COMPL-1).
//
// Запись заявки принадлежит Tenant Management (10e/11), планировщик её
// только исполняет и сообщает состояние (UpdateDataRequestStatus). Задание
// ставит сам планировщик — по событию tenant.data-request.created и
// подхватом незаявленных (data-request-scan): сторонние модули в очередь
// планировщика не пишут (tenant-isolation.md, раздел 5.1).
package datareq

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/jobs"
	tenantport "alveola/internal/tenant/port"
)

// ExportArgs — задание выгрузки данных организации по заявке.
type ExportArgs struct {
	RequestID uuid.UUID `json:"request_id"`
	TenantID  uuid.UUID `json:"tenant_id"`
}

// Kind — тип задания river.
func (ExportArgs) Kind() string { return "scheduler.data_export" }

// ExportMaxAttempts — попыток выгрузки. Отсрочка river растёт как четвёртая
// степень номера попытки: восемь попыток — около полутора часов повторов;
// после последней заявка переходит в FAILED с причиной, и Owner видит,
// что выгрузку нужно запросить заново.
const ExportMaxAttempts = 8

// InsertOpts — постановка задания заявки: уникально по аргументам
// (заявке) во всех состояниях, кроме отменённого и отброшенного, — повтор
// события и подхват не ставят второго задания (10k/02, взаимное
// исключение прогонов одного типа).
func InsertOpts(maxAttempts int) *jobs.InsertOpts {
	return &jobs.InsertOpts{MaxAttempts: maxAttempts, UniqueOpts: jobs.UniqueOpts{ByArgs: true}}
}

// Archives — объектное хранилище архивов выгрузки (adapter/objstore).
type Archives interface {
	// Put записывает архив key из потока неизвестной длины; размер записанного.
	Put(ctx context.Context, key string, r io.Reader) (int64, error)
	// Remove удаляет архив key; его нет — не ошибка.
	Remove(ctx context.Context, key string) error
	// URI — адрес архива key (s3://бакет/ключ), который хранит заявка.
	URI(key string) string
	// Key — ключ архива по адресу заявки; ok = false — адрес не этого
	// хранилища.
	Key(uri string) (key string, ok bool)
	// RemovePrefix удаляет все архивы с префиксом ключа и возвращает их
	// число (удаление данных организации, R1.5.3).
	RemovePrefix(ctx context.Context, prefix string) (int, error)
}

// ArchiveKey — ключ архива выгрузки: префикс организации нужен удалению
// её данных (R1.5.3) — архивы организации удаляются по префиксу.
func ArchiveKey(tenantID, requestID uuid.UUID) string {
	return "exports/" + tenantID.String() + "/" + requestID.String() + ".zip"
}

// TenantPrefix — префикс архивов организации.
func TenantPrefix(tenantID uuid.UUID) string { return "exports/" + tenantID.String() + "/" }

// Planner ставит задания заявок в очередь планировщика.
type Planner struct {
	tx    func(ctx context.Context, fn func(pgx.Tx) error) error
	queue jobs.Enqueuer
}

// NewPlanner — постановка в очередь queue в транзакциях inTx (пул
// приложения, InPlatformTx: таблицы river не под RLS).
func NewPlanner(inTx func(ctx context.Context, fn func(pgx.Tx) error) error, queue jobs.Enqueuer) *Planner {
	return &Planner{tx: inTx, queue: queue}
}

// Plan ставит задание заявки вида kind. Повтор — без второго задания
// (уникальность по аргументам). Вид, которого планировщик не исполняет, —
// ошибка: событие нового вида от более нового производителя ждёт
// обновления планировщика в очереди повторов, а не теряется.
func (p *Planner) Plan(ctx context.Context, kind tenantport.DataRequestKind, requestID, tenantID uuid.UUID) error {
	var (
		args jobs.JobArgs
		opts *jobs.InsertOpts
	)
	switch kind {
	case tenantport.DataRequestExport:
		args, opts = ExportArgs{RequestID: requestID, TenantID: tenantID}, InsertOpts(ExportMaxAttempts)
	case tenantport.DataRequestDeletion:
		args, opts = DeleteArgs{RequestID: requestID, TenantID: tenantID}, InsertOpts(DeleteMaxAttempts)
	default:
		return fmt.Errorf("scheduler: вид заявки %q не исполняется", kind)
	}
	return p.tx(ctx, func(tx pgx.Tx) error { return p.queue.Enqueue(ctx, tx, args, opts) })
}

// failureReason — причина отказа для заявки: суть ошибки без подробностей
// длиннее разумного (Owner видит её в состоянии заявки).
func failureReason(err error) string {
	s := err.Error()
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	const maxReason = 300
	if len([]rune(s)) > maxReason {
		s = string([]rune(s)[:maxReason])
	}
	return s
}

// now — время в UTC без монотонной составляющей (сравнения со временем из
// базы).
func now(clk interface{ Now() time.Time }) time.Time { return clk.Now().UTC().Round(0) }
