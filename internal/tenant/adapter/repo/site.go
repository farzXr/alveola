package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"alveola/internal/platform/pg"
	"alveola/internal/tenant/adapter/repo/models"
	"alveola/internal/tenant/app/sites"
	"alveola/internal/tenant/domain"
)

// SiteRepo — площадки в tenants.sites (R1.3.5). Организация задана
// контекстом транзакции (InTenantTx) и аргументом не передаётся
// (10e/12-repository.puml, noTenantArgRule). Перечень и выборки с
// условием по архивации — SQL-строкой: их условие видно целиком, а
// вставка — моделью Bob.
type SiteRepo struct{}

var _ sites.Repository = SiteRepo{}

// NewSiteRepo возвращает репозиторий.
func NewSiteRepo() SiteRepo { return SiteRepo{} }

// nameTaken — нарушение частичного уникального индекса имени площадки
// (у индекса нет ограничения, и dberrors его не знает).
func nameTaken(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "sites_tenant_name_key"
}

// Insert добавляет площадку; имя занято — domain.ErrSiteNameTaken.
func (SiteRepo) Insert(ctx context.Context, tx pgx.Tx, s domain.Site) error {
	created := s.CreatedAt.UTC()
	_, err := models.Sites.Insert(&models.SiteSetter{
		SiteID:      &s.ID,
		TenantID:    &s.TenantID,
		Name:        &s.Name,
		Description: &sql.Null[string]{V: s.Description, Valid: s.Description != ""},
		CreatedAt:   &created,
	}).Exec(ctx, pg.Bob(tx))
	if nameTaken(err) {
		return domain.ErrSiteNameTaken
	}
	if err != nil {
		return fmt.Errorf("tenants.sites: вставка: %w", err)
	}
	return nil
}

const siteColumns = `site_id, tenant_id, name, COALESCE(description, ''), created_at, archived_at`

func scanSite(row pgx.Row) (domain.Site, error) {
	var (
		s        domain.Site
		archived *time.Time
	)
	if err := row.Scan(&s.ID, &s.TenantID, &s.Name, &s.Description, &s.CreatedAt, &archived); err != nil {
		return domain.Site{}, err
	}
	s.CreatedAt = s.CreatedAt.UTC()
	if archived != nil {
		s.ArchivedAt = archived.UTC()
	}
	return s, nil
}

// Get — действующая площадка организации контекста; forUpdate — со
// строковой блокировкой до конца транзакции (изменение, архивация).
// Нет, чужая или архивирована — domain.ErrSiteNotFound.
func (SiteRepo) Get(ctx context.Context, tx pgx.Tx, id uuid.UUID, forUpdate bool) (domain.Site, error) {
	q := `SELECT ` + siteColumns + ` FROM tenants.sites WHERE site_id = $1 AND archived_at IS NULL`
	if forUpdate {
		q += ` FOR UPDATE`
	}
	s, err := scanSite(tx.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Site{}, domain.ErrSiteNotFound
	}
	if err != nil {
		return domain.Site{}, fmt.Errorf("tenants.sites: чтение: %w", err)
	}
	return s, nil
}

// Update сохраняет имя и описание; имя занято — domain.ErrSiteNameTaken.
func (SiteRepo) Update(ctx context.Context, tx pgx.Tx, s domain.Site) error {
	_, err := tx.Exec(ctx, `UPDATE tenants.sites SET name = $2, description = NULLIF($3, '') WHERE site_id = $1`,
		s.ID, s.Name, s.Description)
	if nameTaken(err) {
		return domain.ErrSiteNameTaken
	}
	if err != nil {
		return fmt.Errorf("tenants.sites: изменение: %w", err)
	}
	return nil
}

// List — действующие площадки после курсора (имя, идентификатор) по
// имени; ids не nil — только эти.
func (SiteRepo) List(ctx context.Context, tx pgx.Tx, after sites.Cursor, limit int32, ids []uuid.UUID) ([]domain.Site, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+siteColumns+` FROM tenants.sites
		WHERE archived_at IS NULL
		  AND ($4::uuid[] IS NULL OR site_id = ANY($4))
		  AND (name, site_id) > ($1, $2)
		ORDER BY name, site_id
		LIMIT $3`, after.Name, after.SiteID, limit, ids)
	if err != nil {
		return nil, fmt.Errorf("tenants.sites: перечень: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Site, error) { return scanSite(r) })
	if err != nil {
		return nil, fmt.Errorf("tenants.sites: перечень: %w", err)
	}
	return out, nil
}

// Archive отмечает площадку удаляемой (archived_at) — первый шаг удаления
// (06-data-contracts.md, раздел 4.1.1, п. 2); Restore снимает отметку,
// если удаление отказано из-за ссылок.
func (SiteRepo) Archive(ctx context.Context, tx pgx.Tx, id uuid.UUID, at time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE tenants.sites SET archived_at = $2 WHERE site_id = $1`, id, at.UTC()); err != nil {
		return fmt.Errorf("tenants.sites: архивация: %w", err)
	}
	return nil
}

// Restore — см. Archive. Имя площадки за время архивации могло занять
// новая площадка — domain.ErrSiteNameTaken.
func (SiteRepo) Restore(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE tenants.sites SET archived_at = NULL WHERE site_id = $1`, id)
	if nameTaken(err) {
		return domain.ErrSiteNameTaken
	}
	if err != nil {
		return fmt.Errorf("tenants.sites: снятие архивации: %w", err)
	}
	return nil
}

// Delete удаляет архивированную площадку.
func (SiteRepo) Delete(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM tenants.sites WHERE site_id = $1 AND archived_at IS NOT NULL`, id); err != nil {
		return fmt.Errorf("tenants.sites: удаление: %w", err)
	}
	return nil
}

// All — все площадки организации контекста, включая архивированные:
// источник истины отношений site#organization для сверки (R1.3.4) —
// архивированная площадка сохраняет отношение до удаления строки.
func (SiteRepo) All(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `SELECT site_id FROM tenants.sites`)
	if err != nil {
		return nil, fmt.Errorf("tenants.sites: все площадки: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("tenants.sites: все площадки: %w", err)
	}
	return ids, nil
}

// CountSites — quota.Counter: действующие площадки организации контекста
// (предел площадок тарифа, FR-11a). Архивированная (удаляемая) места не
// занимает.
func (MemberRepo) CountSites(ctx context.Context, tx pgx.Tx) (int, error) {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM tenants.sites WHERE archived_at IS NULL`).Scan(&n); err != nil {
		return 0, fmt.Errorf("tenants.sites: подсчёт: %w", err)
	}
	return n, nil
}
