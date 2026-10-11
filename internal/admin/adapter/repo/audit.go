// Package repo — исходящие адаптеры модуля admin к PostgreSQL (схема
// audit). Модели Bob в models/ и dberrors/ порождает make gen-db.
package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stephenafamo/bob/dialect/psql"
	"github.com/stephenafamo/bob/dialect/psql/im"
	"github.com/stephenafamo/bob/types"

	"alveola/internal/admin/adapter/repo/models"
	"alveola/internal/admin/app/audit"
	"alveola/internal/platform/pg"
)

// AuditRepo — журнал аудита в audit.audit_log через pg.AuditPool (роль
// alveola_audit_writer: только INSERT). Методов изменения и удаления нет.
type AuditRepo struct {
	pool *pg.AuditPool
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
