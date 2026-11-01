// Package repo — исходящие адаптеры модуля admin к PostgreSQL (схема
// audit). Модели Bob в models/ и dberrors/ порождает make gen-db.
package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stephenafamo/bob/dialect/psql"
	"github.com/stephenafamo/bob/dialect/psql/im"
	"github.com/stephenafamo/bob/types"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/admin/adapter/repo/models"
	"alveola/internal/admin/app/audit"
	"alveola/internal/platform/pg"
)

// AuditRepo — журнал аудита в audit.audit_log через pg.AuditPool (роль
// alveola_audit_writer: только INSERT). Методов изменения и удаления нет.
type AuditRepo struct {
	pool     *pg.AuditPool
	failures metric.Int64Counter
}

// FailuresMetric — отказы записи в журнал аудита (R1.7.3): любой отказ —
// оповещение AL-AUDIT-FAIL (07-slo-catalog.md, раздел 15: «доля отказов
// записи в журнал — 0»; плейбук 13-runbook.md, 4.35). Действие консоли без
// записи не выполняется (R1.4.2, audit-first), поэтому отказ записи —
// отказ операции сотрудника, а не тихая потеря.
const FailuresMetric = "alveola_audit_write_failures"

// WithMetrics подключает счётчик отказов записи и возвращает репозиторий.
func (r *AuditRepo) WithMetrics(mp metric.MeterProvider) (*AuditRepo, error) {
	c, err := mp.Meter("alveola/internal/admin").Int64Counter(FailuresMetric,
		metric.WithDescription("Отказы записи в журнал аудита"))
	if err != nil {
		return nil, err
	}
	r.failures = c
	return r, nil
}

// failed учитывает отказ записи.
func (r *AuditRepo) failed(ctx context.Context) {
	if r.failures != nil {
		r.failures.Add(ctx, 1)
	}
}

var _ audit.Repository = (*AuditRepo)(nil)

// NewAuditRepo возвращает репозиторий журнала.
func NewAuditRepo(pool *pg.Pool) *AuditRepo {
	return &AuditRepo{pool: pool.AuditPool()}
}

// Append добавляет запись.
//
// Вставка — без RETURNING. models.AuditLogs.Insert всегда дописывает
// RETURNING всех колонок, а RETURNING требует права SELECT и проверки
// новой строки политикой SELECT; у роли записи нет ни того, ни другого
// (компоненту, который пишет журнал, читать его не нужно). Поэтому запрос
// строится psql.Insert с теми же колонками и значениями из AuditLogSetter.
func (r *AuditRepo) Append(ctx context.Context, e audit.Entry) error {
	if err := e.Validate(); err != nil {
		return err
	}
	setter := toSetter(e)
	insert := psql.Insert(
		im.Into(models.AuditLogs.NameAsExpr(), models.AuditLogs.Columns.Names()...),
		setter,
	)
	err := r.pool.InTx(ctx, func(tx pgx.Tx) error {
		_, err := insert.Exec(ctx, pg.Bob(tx))
		return err
	})
	if err != nil {
		r.failed(ctx)
		return fmt.Errorf("журнал аудита: %w", err)
	}
	return nil
}

// AppendTx добавляет запись в транзакции действия tx: переключает её на
// роль записи журнала (pg.EnterAuditWriter) и вставляет запись. Действие
// и запись — одна транзакция (уничтожение ключа организации, R1.5.4);
// после вызова в tx доступна только вставка в журнал.
func (r *AuditRepo) AppendTx(ctx context.Context, tx pgx.Tx, e audit.Entry) error {
	return r.appendTx(ctx, tx, e, false)
}

// AppendTxOnce — AppendTx, пропускающий запись, идентификатор которой
// (audit_id) уже есть в журнале: повтор действия после сбоя вставляет
// запись, заготовленную при первой попытке, ровно один раз (уничтожение
// ключей в OpenBao, R2.1.4: запись журнала — до стирания ключей, и
// стирание, прерванное сбоем, повторяется с тем же идентификатором).
// ON CONFLICT DO NOTHING без цели: единственное ограничение уникальности
// журнала — первичный ключ audit_id; права сверх вставки роли записи не
// нужны, журнал остаётся недоступным ей для чтения.
func (r *AuditRepo) AppendTxOnce(ctx context.Context, tx pgx.Tx, e audit.Entry) error {
	return r.appendTx(ctx, tx, e, true)
}

func (r *AuditRepo) appendTx(ctx context.Context, tx pgx.Tx, e audit.Entry, once bool) error {
	if err := e.Validate(); err != nil {
		return err
	}
	if err := pg.EnterAuditWriter(ctx, tx); err != nil {
		r.failed(ctx)
		return err
	}
	insert := psql.Insert(
		im.Into(models.AuditLogs.NameAsExpr(), models.AuditLogs.Columns.Names()...),
		toSetter(e),
	)
	if once {
		insert.Apply(im.OnConflict().DoNothing())
	}
	if _, err := insert.Exec(ctx, pg.Bob(tx)); err != nil {
		r.failed(ctx)
		return fmt.Errorf("журнал аудита: %w", err)
	}
	return nil
}

func toSetter(e audit.Entry) *models.AuditLogSetter {
	actorType, phase := string(e.Actor.Type), string(e.Phase)
	occurred := e.OccurredAt.UTC()
	return &models.AuditLogSetter{
		AuditID:               &e.AuditID,
		TenantID:              nullUUID(e.TenantID),
		TenantNameCiphertext:  &sql.Null[[]byte]{V: e.TenantNameCiphertext, Valid: e.TenantNameCiphertext != nil},
		ActorType:             &actorType,
		ActorID:               &e.Actor.ID,
		Action:                &e.Action,
		TargetType:            &e.TargetType,
		TargetID:              &e.TargetID,
		ReasonCode:            &e.ReasonCode,
		BeforeStateCiphertext: nullJSON(e.BeforeStateCiphertext),
		AfterStateCiphertext:  nullJSON(e.AfterStateCiphertext),
		Phase:                 &phase,
		CorrelationID:         nullUUID(e.CorrelationID),
		Outcome:               &sql.Null[string]{V: string(e.Outcome), Valid: e.Outcome != ""},
		OccurredAt:            &occurred,
	}
}

// nullUUID — uuid.Nil означает NULL (организация не задана).
func nullUUID(id uuid.UUID) *sql.Null[uuid.UUID] {
	return &sql.Null[uuid.UUID]{V: id, Valid: id != uuid.Nil}
}

func nullJSON(raw json.RawMessage) *sql.Null[types.JSON[json.RawMessage]] {
	return &sql.Null[types.JSON[json.RawMessage]]{V: types.NewJSON(raw), Valid: len(raw) > 0}
}

// AuditReader — чтение журнала ролью alveola_audit_reader (строка И-9
// реестра служебных доступов): выборка поперёк организаций, включая
// записи уровня платформы. Права записи у роли нет, у роли записи нет
// права чтения — роли разделены (10j/08, auditRole).
type AuditReader struct {
	pool *pg.Pool
}

var _ audit.Reader = (*AuditReader)(nil)

// NewAuditReader возвращает чтение журнала.
func NewAuditReader(pool *pg.Pool) *AuditReader { return &AuditReader{pool: pool} }

// auditColumns — колонки записи в порядке scanEntry.
const auditColumns = `audit_id, tenant_id, tenant_name_ciphertext, actor_type, actor_id, action, target_type,
	target_id, reason_code, before_state_ciphertext, after_state_ciphertext, phase, correlation_id, outcome, occurred_at`

// Query — audit.Reader: записи по отбору, новые первыми (индексы
// audit_log_tenant_occurred_idx и audit_log_actor_occurred_idx). Только
// записи сотрудников платформы (журнал операторов, actorType
// platformOperator контракта): запись автоматики — уничтожение ключей
// организации сагой удаления (субъект SYSTEM, R1.5.4) — в таблице есть, но
// действием оператора не является.
func (r *AuditReader) Query(ctx context.Context, f audit.Filter) ([]audit.Entry, error) {
	var (
		tenant       *uuid.UUID
		actor        *string
		from, to     *time.Time
		afterAt      *time.Time
		afterID      *uuid.UUID
		actionFilter = f.Actions
	)
	if f.TenantID != uuid.Nil {
		tenant = &f.TenantID
	}
	if f.ActorID != "" {
		actor = &f.ActorID
	}
	if !f.From.IsZero() {
		v := f.From.UTC()
		from = &v
	}
	if !f.To.IsZero() {
		v := f.To.UTC()
		to = &v
	}
	if f.After != nil {
		at := f.After.OccurredAt.UTC()
		afterAt, afterID = &at, &f.After.AuditID
	}
	if actionFilter == nil {
		actionFilter = []string{}
	}
	var out []audit.Entry
	// И-9 tenant-isolation.md: чтение журнала операторов поперёк организаций.
	err := r.pool.InSystemTx(ctx, pg.RoleAuditReader, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+auditColumns+` FROM audit.audit_log
			WHERE actor_type = 'PLATFORM_OPERATOR'
			  AND ($1::uuid IS NULL OR tenant_id = $1)
			  AND (cardinality($2::text[]) = 0 OR action = ANY ($2))
			  AND ($3::text IS NULL OR actor_id = $3)
			  AND ($4::timestamptz IS NULL OR occurred_at >= $4)
			  AND ($5::timestamptz IS NULL OR occurred_at < $5)
			  AND ($6::timestamptz IS NULL OR (occurred_at, audit_id) < ($6, $7::uuid))
			ORDER BY occurred_at DESC, audit_id DESC
			LIMIT $8`, tenant, actionFilter, actor, from, to, afterAt, afterID, f.Limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanEntry)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("журнал аудита: чтение: %w", err)
	}
	return out, nil
}

// ByCorrelation — audit.Reader: запись фазы phase операции corr.
func (r *AuditReader) ByCorrelation(ctx context.Context, corr uuid.UUID, phase audit.Phase) (audit.Entry, bool, error) {
	var (
		e     audit.Entry
		found bool
	)
	// И-9 tenant-isolation.md: запись начала операции для её завершения.
	err := r.pool.InSystemTx(ctx, pg.RoleAuditReader, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+auditColumns+` FROM audit.audit_log
			WHERE correlation_id = $1 AND phase = $2
			ORDER BY occurred_at, audit_id
			LIMIT 1`, corr, string(phase))
		if err != nil {
			return err
		}
		all, err := pgx.CollectRows(rows, scanEntry)
		if err != nil {
			return err
		}
		if len(all) > 0 {
			e, found = all[0], true
		}
		return nil
	})
	if err != nil {
		return audit.Entry{}, false, fmt.Errorf("журнал аудита: чтение операции: %w", err)
	}
	return e, found, nil
}

// scanEntry — строка audit.audit_log в записи журнала.
func scanEntry(row pgx.CollectableRow) (audit.Entry, error) {
	var (
		e                audit.Entry
		tenant, corr     *uuid.UUID
		actorType, phase string
		outcome          *string
		before, after    []byte
		tenantName       []byte
	)
	if err := row.Scan(&e.AuditID, &tenant, &tenantName, &actorType, &e.Actor.ID, &e.Action, &e.TargetType,
		&e.TargetID, &e.ReasonCode, &before, &after, &phase, &corr, &outcome, &e.OccurredAt); err != nil {
		return audit.Entry{}, err
	}
	if tenant != nil {
		e.TenantID = *tenant
	}
	if corr != nil {
		e.CorrelationID = *corr
	}
	if outcome != nil {
		e.Outcome = audit.Outcome(*outcome)
	}
	e.Actor.Type, e.Phase, e.OccurredAt = audit.ActorType(actorType), audit.Phase(phase), e.OccurredAt.UTC()
	e.TenantNameCiphertext, e.BeforeStateCiphertext, e.AfterStateCiphertext = tenantName, before, after
	return e, nil
}
