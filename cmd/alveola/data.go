package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/pg"
	"alveola/internal/scheduler/app/datareq"
	tenantport "alveola/internal/tenant/port"
)

// dataUsage — справка служебной подкоманды data.
const dataUsage = `использование:
  alveola data retry --tenant <tenant_id> --request <request_id>`

// dataCmd — служебные операции над заявками на данные организации
// (R1.5.3): возобновление прерванного удаления (13-runbook.md, 4.34 —
// после устранения причины отказа шага). В кластере — kubectl exec в под
// приложения.
func dataCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(dataUsage)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	switch args[0] {
	case "retry":
		return dataRetry(ctx, cfg, args[1:], stdout)
	default:
		return fmt.Errorf("data: неизвестная операция %q\n%s", args[0], dataUsage)
	}
}

// dataRetry возобновляет прерванную заявку на удаление: заявка FAILED →
// IN_PROGRESS (шаги с отказом снова ожидают, выполненные остаются
// выполненными), задание саги — в очередь планировщика (уникально по
// заявке: исполняемое задание второе не получает). Сага идёт только
// вперёд (10k/07, sagaRule): обязанность удалить данные с отказом шага не
// исчезает, и возобновление — повтор, а не откат.
func dataRetry(ctx context.Context, cfg config.Config, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("data retry", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tenantArg := fs.String("tenant", "", "организация")
	requestArg := fs.String("request", "", "заявка на удаление")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, dataUsage)
	}
	tenantID, err1 := uuid.Parse(*tenantArg)
	requestID, err2 := uuid.Parse(*requestArg)
	if err1 != nil || err2 != nil {
		return errors.New(dataUsage)
	}
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer cleanup()
	tenants, err := newTenantOutboxService(pool, clock.System{})
	if err != nil {
		return err
	}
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
	// Постановка без запуска клиента: исполнители — у процесса serve.
	queue, err := jobs.NewInsertOnly(pool, "scheduler")
	if err != nil {
		return err
	}
	if err := datareq.NewPlanner(pool.InPlatformTx, queue).Plan(ctx, tenantport.DataRequestDeletion, requestID, tenantID); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "request_id: %s\nstatus: %s\njob: scheduled\n", requestID, status)
	return err
}
