package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	adminport "alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/ch"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/objectstore"
	"alveola/internal/platform/pg"
	schedulerobjstore "alveola/internal/scheduler/adapter/objstore"
	"alveola/internal/scheduler/app/datareq"
	"alveola/internal/telemetry/aggregation/adapter/chquery"
	"alveola/internal/telemetry/ingestion/adapter/chsink"
	ingestionport "alveola/internal/telemetry/ingestion/port"
	tenantport "alveola/internal/tenant/port"
)

// dataUsage — справка служебной подкоманды data.
const dataUsage = `использование:
  alveola data retry --tenant <tenant_id> --request <request_id>
  alveola data replay-deletions --operator <operator_id>
  alveola data replay-telemetry --since <RFC 3339> [--workers <n>]
  alveola data migrate-keys`

// dataCmd — служебные операции над заявками на данные организации:
// возобновление прерванного удаления (R1.5.3; 13-runbook.md, 4.34 —
// после устранения причины отказа шага) и повтор журнала уничтожений
// ключей после восстановления резервной копии (R1.5.4; 4.42,
// deploy/staging/restore.sh), повтор показаний в ClickHouse после его
// восстановления из копии (R2.1.3), перенос ключей организаций в OpenBao
// (R2.1.4). В кластере — kubectl exec в под приложения либо задание из
// шаблона его пода (restore.sh).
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
	case "replay-deletions":
		return dataReplayDeletions(ctx, cfg, args[1:], stdout)
	case "replay-telemetry":
		return dataReplayTelemetry(ctx, cfg, args[1:], stdout)
	case "migrate-keys":
		return dataMigrateKeys(ctx, cfg, stdout)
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

// dataReplayDeletions повторяет журнал уничтожений ключей после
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
func dataReplayDeletions(ctx context.Context, cfg config.Config, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("data replay-deletions", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	operatorArg := fs.String("operator", "", "оператор восстановления")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, dataUsage)
	}
	// Идентификатор учётной записи, а не адрес: в журнале аудита
	// персональных данных открытым текстом нет.
	operator, err := uuid.Parse(*operatorArg)
	if err != nil {
		return fmt.Errorf("data replay-deletions: --operator — идентификатор учётной записи оператора (UUID)\n%s", dataUsage)
	}
	if cfg.DataLifecycle.Bucket == "" {
		return datareq.ErrNoKeyJournal
	}
	bucket, err := objectstore.Open(cfg.ObjectStore, cfg.DataLifecycle.Bucket)
	if err != nil {
		return err
	}
	entries, err := schedulerobjstore.NewJournal(bucket).List(ctx)
	if err != nil {
		return err
	}
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer cleanup()
	clk := clock.System{}
	tenants, err := newTenantOutboxService(pool, clk)
	if err != nil {
		return err
	}
	queue, err := jobs.NewInsertOnly(pool, "scheduler")
	if err != nil {
		return err
	}
	vault, err := newKeyVault(cfg, pool)
	if err != nil {
		return err
	}
	keys, planner := newKeyDestruction(pool, clk, vault), datareq.NewPlanner(pool.InPlatformTx, queue)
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

// dataReplayTelemetry — вторая половина восстановления ClickHouse
// (12-deployment-plan.md, раздел 4.1; TC-RPO-01): копия, снятая в момент
// --since (начало суточной копии clickhouse-backup), не содержит
// показаний, записанных после неё. Они остаются в исходящей таблице
// ingestion.outbox 7 суток — столько же, сколько в Kafka на R2, — и
// повторяются в ClickHouse тем же приёмником (chsink): каждое событие,
// запись которого приёмник подтвердил не раньше --since
// (msgbus/inproc.Replay). Повтор показания, бывшего в копии, readings
// схлопывает (ReplacingMergeTree), но агрегаты складывают его с учтённым,
// поэтому затем часовые и суточные агрегаты месяцев повторённых показаний
// пересчитываются из показаний заменой партиции
// (chquery.RebuildAggregates).
//
// Только при остановленном приёме (restore.sh выполняет повтор до запуска
// приложения): показание, записанное приёмником между пересчётом и
// заменой партиции, в агрегаты не попало бы. Повтор безопасен — вставки
// идемпотентны, пересчёт замещает партиции целиком.
func dataReplayTelemetry(ctx context.Context, cfg config.Config, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("data replay-telemetry", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sinceArg := fs.String("since", "", "момент копии ClickHouse")
	workers := fs.Int("workers", 8, "параллельных вставок")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, dataUsage)
	}
	since, err := time.Parse(time.RFC3339, *sinceArg)
	if err != nil {
		return fmt.Errorf("data replay-telemetry: --since — момент RFC 3339 с поясом (2026-10-26T03:15:00Z)\n%s", dataUsage)
	}
	if *workers <= 0 {
		return fmt.Errorf("data replay-telemetry: --workers — положительное число\n%s", dataUsage)
	}
	pool, closePool, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer closePool()
	conn, closeCH, err := ch.New(ctx, cfg.CH)
	if err != nil {
		return err
	}
	defer closeCH()
	sink, err := chsink.New(conn, clock.System{}, nil)
	if err != nil {
		return err
	}
	var (
		mu     sync.Mutex
		months = map[int]struct{}{}
	)
	stats, err := inproc.Replay(ctx, pool, ingestionOutbox, chsink.Consumer, since, *workers,
		func(ctx context.Context, e msgbus.Event) error {
			v, err := msgbus.Decode[ingestionport.TelemetryValidated](e)
			if err != nil {
				return err
			}
			if err := sink.Handle(ctx, e); err != nil {
				return err
			}
			at := v.ObservedAt.UTC()
			mu.Lock()
			months[at.Year()*100+int(at.Month())] = struct{}{}
			mu.Unlock()
			return nil
		})
	if _, perr := fmt.Fprintf(stdout, "delivered: %d\nreplayed: %d\nmissing: %d\n",
		stats.Delivered, stats.Replayed, stats.Missing); perr != nil && err == nil {
		err = perr
	}
	if err != nil {
		return err
	}
	if stats.Missing > 0 {
		// Событий уже нет в исходящей таблице (очистка через 7 суток):
		// копия старше срока хранения, повтор неполон — это нарушение
		// RPO, а не штатный исход.
		slog.Warn("data replay-telemetry: часть событий удалена из ingestion.outbox по сроку хранения",
			"missing", stats.Missing)
	}
	list := slices.Sorted(maps.Keys(months))
	if err := chquery.New(conn).RebuildAggregates(ctx, list); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "rebuilt_months: %v\n", list)
	return err
}

// dataMigrateKeys переносит ключи организаций из platform.tenant_keys в
// OpenBao (crypto.keystore = openbao, R2.1.4; G5-19): каждую версию —
// записью без перезаписи, затем удаляет из базы перенесённые версии.
// Версия, уже лежащая в OpenBao, сверяется: тот же обёрнутый ключ —
// перенос завершается удалением строки; другой — конфликт (две версии с
// одним номером создали процессы с разными хранилищами во время
// переключения): строка остаётся, подкоманда завершается ошибкой, и
// конфликт разбирает оператор (13-runbook.md, 4.45). Повтор безопасен:
// перенесённое пропускается.
func dataMigrateKeys(ctx context.Context, cfg config.Config, stdout io.Writer) error {
	if cfg.Crypto.KeyStore != "openbao" {
		return errors.New("data migrate-keys: нужен crypto.keystore=openbao")
	}
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer cleanup()
	vault, err := newKeyVault(cfg, pool)
	if err != nil {
		return err
	}
	var tenants []uuid.UUID
	// И-6 tenant-isolation.md: перечень организаций.
	if err := pool.InSystemTx(ctx, pg.RoleTenantScanner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT tenant_id FROM tenants.tenants ORDER BY tenant_id`)
		if err != nil {
			return err
		}
		tenants, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	}); err != nil {
		return fmt.Errorf("data migrate-keys: организации: %w", err)
	}
	legacy := pgkeys.New(pool)
	var moved, conflicts int
	for _, tenantID := range tenants {
		keys, err := legacy.All(ctx, tenantID)
		if err != nil {
			return err
		}
		var done []int32
		for _, k := range keys {
			created, err := vault.Insert(ctx, tenantID, k)
			if err != nil {
				return err
			}
			if !created {
				existing, _, err := vault.Version(ctx, tenantID, k.Version)
				if err != nil {
					return err
				}
				if !bytes.Equal(existing.Wrapped, k.Wrapped) || existing.KEKID != k.KEKID {
					slog.Error("конфликт версии ключа организации: в OpenBao другой ключ с тем же номером",
						"tenant_id", tenantID, "version", k.Version)
					conflicts++
					continue
				}
			}
			done = append(done, k.Version)
		}
		if len(done) == 0 {
			continue
		}
		// И-14 tenant-isolation.md: удаление перенесённых версий.
		if err := pool.InSystemTenantTx(ctx, pg.RoleKeyShredder, tenantID, func(tx pgx.Tx) error {
			return pgkeys.Remove(ctx, tx, done)
		}); err != nil {
			return err
		}
		moved += len(done)
	}
	if _, err := fmt.Fprintf(stdout, "tenants: %d\nmoved: %d\nconflicts: %d\n", len(tenants), moved, conflicts); err != nil {
		return err
	}
	if conflicts > 0 {
		return fmt.Errorf("data migrate-keys: конфликтов версий — %d, строки оставлены в platform.tenant_keys", conflicts)
	}
	return nil
}
