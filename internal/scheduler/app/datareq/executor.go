package datareq

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"alveola/internal/platform/clock"
	"alveola/internal/scheduler/app/lease"
	"alveola/internal/scheduler/domain"
	tenantport "alveola/internal/tenant/port"
)

// ErrArchivesDisabled — хранилище архивов не настроено (datalifecycle.bucket).
var ErrArchivesDisabled = errors.New("хранилище архивов выгрузки не настроено (datalifecycle.bucket)")

// Executor — исполнитель заявок (10k/07).
type Executor struct {
	tenants  tenantport.Tenant
	exporter *Exporter
	archives Archives
	// exportTTL — срок хранения архива (datalifecycle.export_ttl).
	exportTTL time.Duration
	planner   *Planner
	clock     clock.Clock
	logger    *slog.Logger
}

// ExecutorDeps — зависимости исполнителя.
type ExecutorDeps struct {
	Tenants  tenantport.Tenant
	Exporter *Exporter
	// Archives — nil, если хранилище архивов не настроено.
	Archives  Archives
	ExportTTL time.Duration
	Planner   *Planner
	Clock     clock.Clock
	Logger    *slog.Logger
}

// NewExecutor собирает исполнитель.
func NewExecutor(d ExecutorDeps) *Executor {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Executor{tenants: d.Tenants, exporter: d.Exporter, archives: d.Archives, exportTTL: d.ExportTTL,
		planner: d.Planner, clock: d.Clock, logger: d.Logger}
}

// Export исполняет заявку на выгрузку (FR-46): IN_PROGRESS → архив в
// объектном хранилище → READY с адресом архива и сроком. Идемпотентно по
// заявке (10k/02, idempotencyRule): готовая, исполненная и прерванная
// заявки не трогаются, повтор после отказа пишет тот же архив под тем же
// ключом. last — последняя попытка задания: её отказ переводит заявку в
// FAILED с причиной, иначе — повтор river.
func (e *Executor) Export(ctx context.Context, args ExportArgs, f lease.Fence, last bool) (domain.Stats, error) {
	got, err := e.tenants.GetDataRequest(ctx, tenantport.GetDataRequestRequest{RequestID: args.RequestID, TenantID: args.TenantID})
	if err != nil {
		return domain.Stats{}, fmt.Errorf("выгрузка %s: заявка: %w", args.RequestID, err)
	}
	r := got.Request
	if r.Kind != tenantport.DataRequestExport || !r.Status.Active() {
		return domain.Stats{}, nil
	}
	if err := e.status(ctx, r, tenantport.UpdateDataRequestStatusRequest{Status: tenantport.DataRequestInProgress}); err != nil {
		return domain.Stats{}, err
	}
	stats, err := e.export(ctx, r, f)
	switch {
	case err == nil:
		return stats, nil
	case lease.Fenced(err):
		return stats, err
	case last || errors.Is(err, ErrArchivesDisabled):
		e.logger.ErrorContext(ctx, "выгрузка данных организации не выполнена", "request_id", r.RequestID,
			"tenant_id", r.TenantID, "err", err)
		if uerr := e.status(ctx, r, tenantport.UpdateDataRequestStatusRequest{Status: tenantport.DataRequestFailed,
			FailureReason: failureReason(err)}); uerr != nil {
			return stats, errors.Join(err, uerr)
		}
		return stats, nil
	default:
		return stats, err
	}
}

func (e *Executor) export(ctx context.Context, r tenantport.DataRequestInfo, f lease.Fence) (domain.Stats, error) {
	if e.archives == nil {
		return domain.Stats{}, ErrArchivesDisabled
	}
	key, write := ArchiveKey(r.TenantID, r.RequestID), func(w io.Writer) (Manifest, error) {
		return e.exporter.Write(ctx, w, r.TenantID, r.RequestID, e.clock.Now())
	}
	if r.SubjectUserID != uuid.Nil {
		// Заявка субъекта (FR-48a, R1.5.5): его данные, а не организации.
		key, write = SubjectArchiveKey(r.TenantID, r.SubjectUserID, r.RequestID), func(w io.Writer) (Manifest, error) {
			return e.exporter.WriteSubject(ctx, w, r.TenantID, r.SubjectUserID, r.RequestID, e.clock.Now())
		}
	}
	// Ограждение (10k/02): объектное хранилище транзакций базы не знает —
	// перед записью архива прогон проверяет, что его не вытеснил новый.
	if err := f.Check(ctx); err != nil {
		return domain.Stats{}, err
	}
	pr, pw := io.Pipe()
	written := make(chan Manifest, 1)
	go func() {
		m, err := write(pw)
		written <- m
		_ = pw.CloseWithError(err) //nolint:errcheck // ошибка канала — у читателя (Put)
	}()
	size, err := e.archives.Put(ctx, key, pr)
	_ = pr.CloseWithError(err) //nolint:errcheck // освобождает писателя, если запись прервалась
	manifest := <-written
	if err != nil {
		return domain.Stats{}, fmt.Errorf("выгрузка %s: архив: %w", r.RequestID, err)
	}
	if err := f.Check(ctx); err != nil {
		return domain.Stats{}, err
	}
	expires := now(e.clock).Add(e.exportTTL)
	if err := e.status(ctx, r, tenantport.UpdateDataRequestStatusRequest{Status: tenantport.DataRequestReady,
		ExportURI: e.archives.URI(key), ExportExpiresAt: expires}); err != nil {
		return domain.Stats{}, err
	}
	var records int64
	for _, file := range manifest.Files {
		records += file.Records
	}
	e.logger.InfoContext(ctx, "выгрузка данных организации готова", "request_id", r.RequestID, "tenant_id", r.TenantID,
		"bytes", size, "records", records, "expires_at", expires)
	return domain.Stats{Items: records}, nil
}

// status — переход заявки; повтор того же состояния порт принимает без
// изменений.
func (e *Executor) status(ctx context.Context, r tenantport.DataRequestInfo, u tenantport.UpdateDataRequestStatusRequest) error {
	u.TenantID, u.RequestID = r.TenantID, r.RequestID
	if _, err := e.tenants.UpdateDataRequestStatus(ctx, u); err != nil {
		return fmt.Errorf("заявка %s → %s: %w", r.RequestID, u.Status, err)
	}
	return nil
}

// scanAll — незавершённые заявки всех организаций в состояниях statuses
// (служебный перебор порта, И-6).
func (e *Executor) scanAll(ctx context.Context, statuses ...tenantport.DataRequestStatus) ([]tenantport.DataRequestInfo, error) {
	return collect(ctx, func(cursor string) ([]tenantport.DataRequestInfo, string, error) {
		r, err := e.tenants.ListDataRequests(ctx, tenantport.ListDataRequestsRequest{Statuses: statuses,
			Page: tenantport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Requests, r.Page.NextCursor, err
	})
}

// ScanGrace — сколько заявка ждёт задания от события, прежде чем подхват
// поставит его сам: событие доставляется за секунды, и подхват не должен
// соревноваться с ним.
const ScanGrace = 10 * time.Minute

// Scan — подхват заявок без задания (data-request-scan): заявка в PENDING
// дольше ScanGrace ставится в очередь повторно — уникальность задания по
// заявке не даёт второго, если первое есть. Нужен на случай, когда
// событие ушло в очередь неразобранных сообщений (NFR-REL-2): заявка не
// должна молча ждать до нарушения срока.
func (e *Executor) Scan(ctx context.Context) (domain.Stats, error) {
	pending, err := e.scanAll(ctx, tenantport.DataRequestPending)
	if err != nil {
		return domain.Stats{}, fmt.Errorf("подхват заявок: %w", err)
	}
	var stats domain.Stats
	var errs []error
	cutoff := now(e.clock).Add(-ScanGrace)
	for _, r := range pending {
		if r.RequestedAt.After(cutoff) {
			continue
		}
		if err := e.planner.Plan(ctx, r.Kind, r.RequestID, r.TenantID); err != nil {
			errs = append(errs, err)
			continue
		}
		stats.Items++
	}
	return stats, errors.Join(errs...)
}

// Expire — истечение архивов выгрузки (export-expiry): готовая заявка
// после срока архива становится COMPLETED, архив удаляется (10e/11:
// «Completed — для выгрузки: … срок ссылки истёк»). Сначала удаляется
// архив, потом меняется состояние: отказ между ними оставит READY без
// архива на час — до следующего прогона, а не архив без заявки навсегда.
func (e *Executor) Expire(ctx context.Context, f lease.Fence) (domain.Stats, error) {
	ready, err := e.scanAll(ctx, tenantport.DataRequestReady)
	if err != nil {
		return domain.Stats{}, fmt.Errorf("истечение архивов: %w", err)
	}
	var stats domain.Stats
	var errs []error
	t := now(e.clock)
	for _, item := range ready {
		if item.ExportExpiresAt.After(t) {
			continue
		}
		if err := e.expire(ctx, item.TenantID, item.RequestID, f); err != nil {
			if lease.Fenced(err) {
				return stats, err
			}
			errs = append(errs, err)
			continue
		}
		stats.Items++
	}
	return stats, errors.Join(errs...)
}

func (e *Executor) expire(ctx context.Context, tenantID, requestID uuid.UUID, f lease.Fence) error {
	got, err := e.tenants.GetDataRequest(ctx, tenantport.GetDataRequestRequest{RequestID: requestID, TenantID: tenantID})
	if err != nil {
		return fmt.Errorf("архив заявки %s: %w", requestID, err)
	}
	r := got.Request
	if r.Status != tenantport.DataRequestReady {
		return nil
	}
	if e.archives != nil {
		if key, ok := e.archives.Key(r.ExportURI); ok {
			if err := f.Check(ctx); err != nil {
				return err
			}
			if err := e.archives.Remove(ctx, key); err != nil {
				return fmt.Errorf("архив заявки %s: %w", requestID, err)
			}
		}
	}
	return e.status(ctx, r, tenantport.UpdateDataRequestStatusRequest{Status: tenantport.DataRequestCompleted})
}
