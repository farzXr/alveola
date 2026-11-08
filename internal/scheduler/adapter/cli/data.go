// Package cli — служебная подкоманда data модуля Scheduler: возобновление
// прерванного удаления данных организации (R1.5.3; 13-runbook.md, 4.34) и
// повтор журнала уничтожений ключей после восстановления резервной копии
// (R1.5.4; 4.42, deploy/staging/restore.sh). Её запускают монолит (alveola
// data) и сервис scheduler (R2.5.6): у каждого свои реализации портов
// Tenant и уничтожения ключей (в процессе либо gRPC).
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/google/uuid"

	adminport "alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/objectstore"
	"alveola/internal/platform/pg"
	schedulerobjstore "alveola/internal/scheduler/adapter/objstore"
	"alveola/internal/scheduler/app/datareq"
	tenantport "alveola/internal/tenant/port"
)

// usage — справка подкоманды; PROG заменяется именем программы.
const usage = `использование:
  PROG data retry --tenant <tenant_id> --request <request_id>
  PROG data replay-deletions --operator <operator_id>`

// Usage — справка подкоманды для программы prog.
func Usage(prog string) string { return strings.ReplaceAll(usage, "PROG", prog) }

// Tenants — заявки на данные модуля tenant.
type Tenants interface {
	GetDataRequest(ctx context.Context, req tenantport.GetDataRequestRequest) (tenantport.GetDataRequestResponse, error)
	UpdateDataRequestStatus(ctx context.Context, req tenantport.UpdateDataRequestStatusRequest) (tenantport.UpdateDataRequestStatusResponse, error)
	ReplayDeletion(ctx context.Context, req tenantport.ReplayDeletionRequest) (tenantport.ReplayDeletionResponse, error)
}

// Deps — окружение подкоманды: пул с правами на очередь схемы scheduler,
// конфигурация (бакет журнала уничтожений), заявки модуля tenant и
// уничтожение ключей модуля admin.
type Deps struct {
	Pool    *pg.Pool
	Config  config.Config
	Tenants Tenants
	Keys    adminport.KeyDestruction
	Prog    string
}

func (d Deps) help() string { return Usage(d.Prog) }

// Run выполняет подкоманду data retry|replay-deletions.
func Run(ctx context.Context, d Deps, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(d.help())
	}
	switch args[0] {
	case "retry":
		return d.retry(ctx, args[1:], stdout)
	case "replay-deletions":
		return d.replayDeletions(ctx, args[1:], stdout)
	default:
		return fmt.Errorf("data: неизвестная операция %q\n%s", args[0], d.help())
	}
}

// retry возобновляет прерванную заявку на удаление: заявка FAILED →
// IN_PROGRESS (шаги с отказом снова ожидают, выполненные остаются
// выполненными), задание саги — в очередь планировщика (уникально по
// заявке: исполняемое задание второе не получает). Сага идёт только
// вперёд (10k/07, sagaRule): обязанность удалить данные с отказом шага не
// исчезает, и возобновление — повтор, а не откат.
func (d Deps) retry(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("data retry", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tenantArg := fs.String("tenant", "", "организация")
	requestArg := fs.String("request", "", "заявка на удаление")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, d.help())
	}
	tenantID, err1 := uuid.Parse(*tenantArg)
	requestID, err2 := uuid.Parse(*requestArg)
	if err1 != nil || err2 != nil {
		return errors.New(d.help())
	}
	tenants := d.Tenants
	got, err := tenants.GetDataRequest(ctx, tenantport.GetDataRequestRequest{RequestID: requestID, TenantID: tenantID})
	if err != nil {
		return err
	}
	if got.Request.Kind != tenantport.DataRequestDeletion {
		return apperr.New(apperr.Invalid, "data retry: возобновляется только заявка на удаление")
	}
	status := got.Request.Status
	if status == tenantport.DataRequestCompleted {
		return apperr.New(apperr.Conflict, "data retry: заявка уже исполнена")
	}
	if status == tenantport.DataRequestFailed {
		if _, err := tenants.UpdateDataRequestStatus(ctx, tenantport.UpdateDataRequestStatusRequest{
			TenantID: tenantID, RequestID: requestID, Status: tenantport.DataRequestInProgress}); err != nil {
			return err
		}
		status = tenantport.DataRequestInProgress
	}
	// Постановка без запуска клиента: исполнители — у процесса планировщика.
	queue, err := jobs.NewInsertOnly(d.Pool, "scheduler")
	if err != nil {
		return err
	}
	if err := datareq.NewPlanner(d.Pool.InPlatformTx, queue).Plan(ctx, tenantport.DataRequestDeletion, requestID, tenantID); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "request_id: %s\nstatus: %s\njob: scheduled\n", requestID, status)
	return err
}

// replayDeletions повторяет журнал уничтожений ключей после
// восстановления резервной копии базы (FR-47a, US-707; R1.5.4). Копия,
// сделанная до удаления организации, вернула её обёрнутые ключи и строки;
// журнал вне базы (key-destructions/ в бакете datalifecycle.bucket)
// восстановлением не откатывается. Для каждой записи:
//
//  1. ключи организации уничтожаются снова — с записью в журнал аудита,
//     субъект — оператор восстановления (--operator, идентификатор его
//     учётной записи платформы), основание — RESTORE_REPLAY: с этого
//     момента шифротексты организации из копии нечитаемы;
//  2. заявка на удаление возобновляется заново (port.ReplayDeletion), а
//     её задание — в очередь планировщика: сага удаляет возвращённые
//     копией строки, показания ClickHouse, учётные записи Keycloak.
//
// Повтор безопасен: уничтоженных ключей нет — без новой записи аудита,
// задание уникально по заявке.
func (d Deps) replayDeletions(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("data replay-deletions", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	operatorArg := fs.String("operator", "", "оператор восстановления")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, d.help())
	}
	// Идентификатор учётной записи, а не адрес: в журнале аудита
	// персональных данных открытым текстом нет.
	operator, err := uuid.Parse(*operatorArg)
	if err != nil {
		return fmt.Errorf("data replay-deletions: --operator — идентификатор учётной записи оператора (UUID)\n%s", d.help())
	}
	if d.Config.DataLifecycle.Bucket == "" {
		return datareq.ErrNoKeyJournal
	}
	bucket, err := objectstore.Open(d.Config.ObjectStore, d.Config.DataLifecycle.Bucket)
	if err != nil {
		return err
	}
	entries, err := schedulerobjstore.NewJournal(bucket).List(ctx)
	if err != nil {
		return err
	}
	queue, err := jobs.NewInsertOnly(d.Pool, "scheduler")
	if err != nil {
		return err
	}
	tenants, keys, planner := d.Tenants, d.Keys, datareq.NewPlanner(d.Pool.InPlatformTx, queue)
	for _, e := range entries {
		destroyed, err := keys.DestroyTenantKeys(ctx, adminport.DestroyTenantKeysRequest{
			TenantID: e.TenantID, DestroyedBy: adminport.KeyDestroyerOperator, DestroyedByID: operator.String(),
			Reason: adminport.KeyReasonRestoreReplay, DataRequestID: e.RequestID,
		})
		if err != nil {
			return err
		}
		replayed, err := tenants.ReplayDeletion(ctx, tenantport.ReplayDeletionRequest{
			TenantID: e.TenantID, RequestID: e.RequestID, RequestedAt: e.RequestedAt})
		if err != nil {
			return err
		}
		if err := planner.Plan(ctx, tenantport.DataRequestDeletion, replayed.Request.RequestID, e.TenantID); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(stdout, "tenant_id: %s\nrequest_id: %s\nkeys_destroyed: %d\n", e.TenantID,
			replayed.Request.RequestID, len(destroyed.DestroyedVersions)); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(stdout, "replayed: %d\n", len(entries))
	return err
}
