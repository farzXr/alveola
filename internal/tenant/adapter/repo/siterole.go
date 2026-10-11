package repo

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"alveola/internal/tenant/app/siteroles"
	"alveola/internal/tenant/domain"
)

// SiteRoleRepo — роли на площадках в tenants.user_site_roles (R1.3.6).
// Организация задана контекстом транзакции (InTenantTx) и аргументом не
// передаётся (10e/12-repository.puml, noTenantArgRule). Запросы —
// SQL-строкой: у вставки есть ON CONFLICT, у перечня — соединение с
// tenants.users, и условие каждого видно целиком.
type SiteRoleRepo struct{}

var _ siteroles.Repository = SiteRoleRepo{}

// NewSiteRoleRepo возвращает репозиторий.
func NewSiteRoleRepo() SiteRoleRepo { return SiteRoleRepo{} }

const siteRoleColumns = `r.grant_id, r.tenant_id, r.user_id, r.site_id, r.role, r.granted_by_user_id, r.granted_at`

func scanSiteRole(row pgx.Row, extra ...any) (domain.SiteRoleGrant, error) {
	var (
		g    domain.SiteRoleGrant
		role string
	)
	dest := append([]any{&g.ID, &g.TenantID, &g.UserID, &g.SiteID, &role, &g.GrantedBy, &g.GrantedAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		return domain.SiteRoleGrant{}, err
	}
	g.Role, g.GrantedAt = domain.SiteRole(role), g.GrantedAt.UTC()
	return g, nil
}

// Upsert выдаёт роль либо заменяет прежнюю роль пользователя на площадке
// (UNIQUE (tenant_id, user_id, site_id): повторная выдача заменяет, а не
// добавляет вторую — 10e/03, invariants). Возвращает сохранённую строку и
// прежнюю роль (пусто — роли не было). Площадки или участника уже нет
// (составной внешний ключ) — domain.ErrSiteNotFound либо
// domain.ErrMemberNotFound.
func (SiteRoleRepo) Upsert(ctx context.Context, tx pgx.Tx, g domain.SiteRoleGrant) (domain.SiteRoleGrant, domain.SiteRole, error) {
	var previous *string
	err := tx.QueryRow(ctx, `
		SELECT role FROM tenants.user_site_roles WHERE user_id = $1 AND site_id = $2 FOR UPDATE`,
		g.UserID, g.SiteID).Scan(&previous)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.SiteRoleGrant{}, "", fmt.Errorf("tenants.user_site_roles: чтение: %w", err)
	}
	saved, err := scanSiteRole(tx.QueryRow(ctx, `
		INSERT INTO tenants.user_site_roles AS r (grant_id, tenant_id, user_id, site_id, role, granted_by_user_id, granted_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (tenant_id, user_id, site_id)
		DO UPDATE SET role = EXCLUDED.role, granted_by_user_id = EXCLUDED.granted_by_user_id,
		              granted_at = EXCLUDED.granted_at
		RETURNING `+siteRoleColumns,
		g.ID, g.TenantID, g.UserID, g.SiteID, string(g.Role), g.GrantedBy, g.GrantedAt.UTC()))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		if pgErr.ConstraintName == "user_site_roles_site_fkey" {
			return domain.SiteRoleGrant{}, "", domain.ErrSiteNotFound
		}
		return domain.SiteRoleGrant{}, "", domain.ErrMemberNotFound
	}
	if err != nil {
		return domain.SiteRoleGrant{}, "", fmt.Errorf("tenants.user_site_roles: выдача: %w", err)
	}
	if previous == nil {
		return saved, "", nil
	}
	return saved, domain.SiteRole(*previous), nil
}

// Get — роль пользователя userID на площадке siteID;
// domain.ErrSiteRoleNotFound — роли нет.
func (SiteRoleRepo) Get(ctx context.Context, tx pgx.Tx, userID, siteID uuid.UUID) (domain.SiteRoleGrant, error) {
	g, err := scanSiteRole(tx.QueryRow(ctx, `
		SELECT `+siteRoleColumns+` FROM tenants.user_site_roles r WHERE r.user_id = $1 AND r.site_id = $2`,
		userID, siteID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.SiteRoleGrant{}, domain.ErrSiteRoleNotFound
	}
	if err != nil {
		return domain.SiteRoleGrant{}, fmt.Errorf("tenants.user_site_roles: чтение: %w", err)
	}
	return g, nil
}

// Delete отзывает роль пользователя userID на площадке siteID;
// domain.ErrSiteRoleNotFound — роли нет.
func (SiteRoleRepo) Delete(ctx context.Context, tx pgx.Tx, userID, siteID uuid.UUID) error {
	tag, err := tx.Exec(ctx, `DELETE FROM tenants.user_site_roles WHERE user_id = $1 AND site_id = $2`, userID, siteID)
	if err != nil {
		return fmt.Errorf("tenants.user_site_roles: отзыв: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrSiteRoleNotFound
	}
	return nil
}

// ForUser — роли пользователя userID по всем площадкам в порядке
// площадок.
func (SiteRoleRepo) ForUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]domain.SiteRoleGrant, error) {
	return collectSiteRoles(tx.Query(ctx, `
		SELECT `+siteRoleColumns+` FROM tenants.user_site_roles r WHERE r.user_id = $1 ORDER BY r.site_id`, userID))
}

// BySite — роли площадки siteID активных участников после курсора after
// (порядок — момент выдачи и идентификатор), не больше limit, с адресом
// участника (шифротекст и имитовставка; FR-28c).
func (SiteRoleRepo) BySite(ctx context.Context, tx pgx.Tx, siteID uuid.UUID, after siteroles.Cursor, limit int32) ([]domain.SiteRoleGrant, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+siteRoleColumns+`, u.email_ciphertext, u.email_hmac
		FROM tenants.user_site_roles r
		JOIN tenants.users u ON u.tenant_id = r.tenant_id AND u.user_id = r.user_id AND u.status = 'ACTIVE'
		WHERE r.site_id = $1 AND (r.granted_at, r.grant_id) > ($2, $3)
		ORDER BY r.granted_at, r.grant_id
		LIMIT $4`, siteID, after.GrantedAt.UTC(), after.GrantID, limit)
	if err != nil {
		return nil, fmt.Errorf("tenants.user_site_roles: перечень площадки: %w", err)
	}
	defer rows.Close()
	var out []domain.SiteRoleGrant
	for rows.Next() {
		var ct, mac []byte
		g, err := scanSiteRole(rows, &ct, &mac)
		if err != nil {
			return nil, fmt.Errorf("tenants.user_site_roles: перечень площадки: %w", err)
		}
		g.SealedEmail = domain.SealedEmail{Ciphertext: ct, MAC: mac}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tenants.user_site_roles: перечень площадки: %w", err)
	}
	return out, nil
}

// DeleteForUser удаляет все роли пользователя userID (исключение
// участника, 10e/08, removeFlow, шаг 4) и возвращает их в порядке
// площадок — в этом порядке пишутся удаления отношений.
func (SiteRoleRepo) DeleteForUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]domain.SiteRoleGrant, error) {
	return collectSiteRoles(tx.Query(ctx, `
		WITH d AS (DELETE FROM tenants.user_site_roles WHERE user_id = $1 RETURNING *)
		SELECT `+siteRoleColumns+` FROM d r ORDER BY r.site_id`, userID))
}

// DeleteForSite удаляет все роли площадки siteID (удаление площадки,
// FR-59) и возвращает их в порядке пользователей.
func (SiteRoleRepo) DeleteForSite(ctx context.Context, tx pgx.Tx, siteID uuid.UUID) ([]domain.SiteRoleGrant, error) {
	return collectSiteRoles(tx.Query(ctx, `
		WITH d AS (DELETE FROM tenants.user_site_roles WHERE site_id = $1 RETURNING *)
		SELECT `+siteRoleColumns+` FROM d r ORDER BY r.user_id`, siteID))
}

// All — роли активных участников организации контекста: желаемое
// состояние отношений site:S#<роль>@user:U сверки (R1.3.4).
func (SiteRoleRepo) All(ctx context.Context, tx pgx.Tx) ([]domain.SiteRoleGrant, error) {
	return collectSiteRoles(tx.Query(ctx, `
		SELECT `+siteRoleColumns+` FROM tenants.user_site_roles r
		JOIN tenants.users u ON u.tenant_id = r.tenant_id AND u.user_id = r.user_id AND u.status = 'ACTIVE'`))
}

func collectSiteRoles(rows pgx.Rows, err error) ([]domain.SiteRoleGrant, error) {
	if err != nil {
		return nil, fmt.Errorf("tenants.user_site_roles: %w", err)
	}
	defer rows.Close()
	var out []domain.SiteRoleGrant
	for rows.Next() {
		g, err := scanSiteRole(rows)
		if err != nil {
			return nil, fmt.Errorf("tenants.user_site_roles: %w", err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tenants.user_site_roles: %w", err)
	}
	return out, nil
}
