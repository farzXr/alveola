package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"alveola/internal/tenant/app/datareq"
	"alveola/internal/tenant/domain"
)

// DataRequestRepo — заявки на выгрузку и удаление данных в
// tenants.data_requests (1050201_tenants_data_requests.sql). Запросы —
// SQL-строками: выборка исполняемой заявки по частичному индексу и
// служебный перебор колонок роли И-6 моделями Bob не выражаются короче.
type DataRequestRepo struct{}

var _ datareq.Repository = DataRequestRepo{}

// NewDataRequestRepo возвращает репозиторий.
func NewDataRequestRepo() DataRequestRepo { return DataRequestRepo{} }

const dataRequestColumns = `request_id, tenant_id, kind, status, requested_by_user_id, export_uri, export_expires_at,
	failure_reason, requested_at, due_at, completed_at, updated_at, steps, subject_user_id`

// Insert — datareq.Repository. Организация строки — из контекста
// транзакции (WITH CHECK политики сверяет то же значение).
func (DataRequestRepo) Insert(ctx context.Context, tx pgx.Tx, r domain.DataRequest) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO tenants.data_requests (`+dataRequestColumns+`)
		VALUES ($1, NULLIF(current_setting('app.tenant_id', true), '')::uuid, $2, $3, $4, NULLIF($5, ''), $6,
		        NULLIF($7, ''), $8, $9, $10, $11, $12, $13)`,
		r.ID, string(r.Kind), string(r.Status), nullUUIDValue(r.RequestedBy), r.ExportURI, nullTimeValue(r.ExportExpiresAt),
		r.FailureReason, r.RequestedAt.UTC(), r.DueAt.UTC(), nullTimeValue(r.CompletedAt), r.UpdatedAt.UTC(), steps(r.Steps),
		nullUUIDValue(r.SubjectUserID))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "data_requests_active_subject_key" {
		return datareq.ErrActiveExists
	}
	if err != nil {
		return fmt.Errorf("tenants.data_requests: вставка: %w", err)
	}
	return nil
}

// Active — datareq.Repository.
func (DataRequestRepo) Active(ctx context.Context, tx pgx.Tx, kind domain.DataRequestKind, subject uuid.UUID) (domain.DataRequest, bool, error) {
	r, err := scanDataRequest(tx.QueryRow(ctx, `
		SELECT `+dataRequestColumns+` FROM tenants.data_requests
		WHERE kind = $1 AND subject_user_id IS NOT DISTINCT FROM $2 AND status IN ('PENDING', 'IN_PROGRESS')`,
		string(kind), nullUUIDValue(subject)))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.DataRequest{}, false, nil
	}
	if err != nil {
		return domain.DataRequest{}, false, fmt.Errorf("tenants.data_requests: исполняемая заявка: %w", err)
	}
	return r, true, nil
}

// Get — datareq.Repository.
func (DataRequestRepo) Get(ctx context.Context, tx pgx.Tx, id uuid.UUID, forUpdate bool) (domain.DataRequest, error) {
	q := `SELECT ` + dataRequestColumns + ` FROM tenants.data_requests WHERE request_id = $1`
	if forUpdate {
		q += ` FOR UPDATE`
	}
	r, err := scanDataRequest(tx.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.DataRequest{}, domain.ErrDataRequestNotFound
	}
	if err != nil {
		return domain.DataRequest{}, fmt.Errorf("tenants.data_requests: чтение: %w", err)
	}
	return r, nil
}

// Update — datareq.Repository.
func (DataRequestRepo) Update(ctx context.Context, tx pgx.Tx, r domain.DataRequest) error {
	_, err := tx.Exec(ctx, `
		UPDATE tenants.data_requests
		SET status = $2, requested_by_user_id = $3, export_uri = NULLIF($4, ''), export_expires_at = $5,
		    failure_reason = NULLIF($6, ''), completed_at = $7, updated_at = $8, steps = $9
		WHERE request_id = $1`,
		r.ID, string(r.Status), nullUUIDValue(r.RequestedBy), r.ExportURI, nullTimeValue(r.ExportExpiresAt),
		r.FailureReason, nullTimeValue(r.CompletedAt), r.UpdatedAt.UTC(), steps(r.Steps))
	if err != nil {
		return fmt.Errorf("tenants.data_requests: изменение: %w", err)
	}
	return nil
}

// List — datareq.Repository: по индексу (tenant_id, request_id DESC);
// заявки субъектов (R1.5.5) — не заявки организации, в перечне их нет.
func (DataRequestRepo) List(ctx context.Context, tx pgx.Tx, statuses []domain.DataRequestStatus, before uuid.UUID,
	limit int32) ([]domain.DataRequest, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+dataRequestColumns+` FROM tenants.data_requests
		WHERE subject_user_id IS NULL AND ($1::uuid IS NULL OR request_id < $1)
		  AND (cardinality($2::text[]) = 0 OR status = ANY ($2))
		ORDER BY request_id DESC
		LIMIT $3`, nullUUIDValue(before), statusStrings(statuses), limit)
	if err != nil {
		return nil, fmt.Errorf("tenants.data_requests: перечень: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.DataRequest, error) { return scanDataRequest(row) })
	if err != nil {
		return nil, fmt.Errorf("tenants.data_requests: перечень: %w", err)
	}
	return out, nil
}

// Scan — datareq.Repository: только колонки, выданные роли И-6.
func (DataRequestRepo) Scan(ctx context.Context, tx pgx.Tx, statuses []domain.DataRequestStatus, after uuid.UUID,
	limit int32) ([]domain.DataRequest, error) {
	rows, err := tx.Query(ctx, `
		SELECT request_id, tenant_id, kind, status, requested_at, due_at, export_expires_at
		FROM tenants.data_requests
		WHERE status = ANY ($1) AND request_id > $2
		ORDER BY request_id
		LIMIT $3`, statusStrings(statuses), after, limit)
	if err != nil {
		return nil, fmt.Errorf("tenants.data_requests: перебор: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.DataRequest, error) {
		var (
			r             domain.DataRequest
			kind, status  string
			exportExpires sql.Null[time.Time]
		)
		if err := row.Scan(&r.ID, &r.TenantID, &kind, &status, &r.RequestedAt, &r.DueAt, &exportExpires); err != nil {
			return domain.DataRequest{}, err
		}
		r.Kind, r.Status, r.ExportExpiresAt = domain.DataRequestKind(kind), domain.DataRequestStatus(status), exportExpires.V
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("tenants.data_requests: перебор: %w", err)
	}
	return out, nil
}

func scanDataRequest(row pgx.Row) (domain.DataRequest, error) {
	var (
		r                        domain.DataRequest
		kind, status             string
		by, subject              sql.Null[uuid.UUID]
		uri, reason              sql.Null[string]
		exportExpires, completed sql.Null[time.Time]
		rawSteps                 []byte
	)
	if err := row.Scan(&r.ID, &r.TenantID, &kind, &status, &by, &uri, &exportExpires, &reason, &r.RequestedAt, &r.DueAt,
		&completed, &r.UpdatedAt, &rawSteps, &subject); err != nil {
		return domain.DataRequest{}, err
	}
	if err := json.Unmarshal(rawSteps, &r.Steps); err != nil {
		return domain.DataRequest{}, fmt.Errorf("шаги заявки: %w", err)
	}
	if len(r.Steps) == 0 {
		r.Steps = nil
	}
	r.Kind, r.Status = domain.DataRequestKind(kind), domain.DataRequestStatus(status)
	r.RequestedBy, r.ExportURI, r.FailureReason, r.SubjectUserID = by.V, uri.V, reason.V, subject.V
	r.ExportExpiresAt, r.CompletedAt = exportExpires.V, completed.V
	return r, nil
}

func statusStrings(statuses []domain.DataRequestStatus) []string {
	out := make([]string, 0, len(statuses))
	for _, s := range statuses {
		out = append(out, string(s))
	}
	return out
}

// nullUUIDValue — uuid.Nil означает NULL.
func nullUUIDValue(id uuid.UUID) sql.Null[uuid.UUID] {
	return sql.Null[uuid.UUID]{V: id, Valid: id != uuid.Nil}
}

// nullTimeValue — нулевое время означает NULL.
func nullTimeValue(t time.Time) sql.Null[time.Time] {
	return sql.Null[time.Time]{V: t.UTC(), Valid: !t.IsZero()}
}

// steps — шаги заявки в jsonb; nil — пустой массив.
func steps(s []domain.DeletionStep) []byte {
	if s == nil {
		s = []domain.DeletionStep{}
	}
	raw, err := json.Marshal(s)
	if err != nil {
		// Шаг — плоская структура из строк, чисел и времени: Marshal не
		// отказывает.
		panic(err)
	}
	return raw
}

// ScheduleTenantDeletion — datareq.Repository: статус, срок удаления,
// окончание пробного периода организации контекста и сброшенные
// статус до блокировки и основание (Tenant.ScheduleDeletion).
func (DataRequestRepo) ScheduleTenantDeletion(ctx context.Context, tx pgx.Tx, t domain.Tenant) error {
	tag, err := tx.Exec(ctx, `
		UPDATE tenants.tenants SET status = $2, deletion_scheduled_at = $3, trial_ends_at = $4,
		    blocked_from_status = $5, status_reason = $6
		WHERE tenant_id = $1`, t.ID, string(t.Status), nullTimeValue(t.DeletionScheduledAt), nullTimeValue(t.TrialEndsAt),
		nullString(string(t.BlockedFrom)), nullString(t.StatusReason))
	if err != nil {
		return fmt.Errorf("tenants.tenants: ожидание удаления: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrTenantNotFound
	}
	return nil
}

// eraserWhere — условие строк организации контекста: та же организация,
// что в политике eraser_delete, — второй барьер на случай снятого RLS.
const eraserWhere = ` WHERE tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid`

// purge удаляет строки организации контекста в таблицах по порядку.
func purge(ctx context.Context, tx pgx.Tx, tables ...string) (int64, error) {
	var n int64
	for _, table := range tables {
		tag, err := tx.Exec(ctx, `DELETE FROM `+table+eraserWhere)
		if err != nil {
			return n, fmt.Errorf("%s: удаление строк организации: %w", table, err)
		}
		n += tag.RowsAffected()
	}
	return n, nil
}

// PurgeSites — datareq.Repository: роли на площадках, затем площадки.
func (DataRequestRepo) PurgeSites(ctx context.Context, tx pgx.Tx) (int64, error) {
	return purge(ctx, tx, "tenants.user_site_roles", "tenants.sites")
}

// PurgeOrganization — datareq.Repository: приглашения (ссылаются на
// пригласившего участника), роли на площадках и площадки, если их шаг не
// успел (внешние ключи на участника и организацию), участники,
// организация.
func (DataRequestRepo) PurgeOrganization(ctx context.Context, tx pgx.Tx) (int64, error) {
	return purge(ctx, tx, "tenants.invitations", "tenants.user_site_roles", "tenants.sites", "tenants.users",
		"tenants.tenants")
}

// AnonymizeRequesters — datareq.Repository: заявитель заявок организации
// контекста — NULL (заявки переживают организацию, FR-48).
func (DataRequestRepo) AnonymizeRequesters(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `
		UPDATE tenants.data_requests SET requested_by_user_id = NULL WHERE requested_by_user_id IS NOT NULL`); err != nil {
		return fmt.Errorf("tenants.data_requests: обезличивание заявителей: %w", err)
	}
	return nil
}
