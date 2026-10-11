package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"alveola/internal/platform/pg"
	"alveola/internal/tenant/adapter/repo/dberrors"
	"alveola/internal/tenant/adapter/repo/models"
	"alveola/internal/tenant/app/members"
	"alveola/internal/tenant/app/tenants"
	"alveola/internal/tenant/domain"
)

// MemberRepo — участники организации в tenants.users. Организация задана
// контекстом транзакции (InTenantTx) и аргументом не передаётся
// (10e/12-repository.puml, noTenantArgRule).
type MemberRepo struct{}

var (
	_ tenants.MemberWriter = MemberRepo{}
	_ members.Repository   = MemberRepo{}
)

// NewMemberRepo возвращает репозиторий.
func NewMemberRepo() MemberRepo { return MemberRepo{} }

// Insert добавляет участника. Пользователь уже состоит в организации
// (своей или чужой: уникальный индекс видит и строки, скрытые политикой)
// — domain.ErrUserHasTenant.
func (MemberRepo) Insert(ctx context.Context, tx pgx.Tx, m domain.Member) error {
	role, status, joined := string(m.Role), string(m.Status), m.JoinedAt.UTC()
	_, err := models.Users.Insert(&models.UserSetter{
		UserID:       &m.UserID,
		TenantID:     &m.TenantID,
		IdpSubjectID: &m.IdPSubjectID,
		Email:        &sql.Null[string]{V: m.Email, Valid: m.Email != ""},
		DisplayName:  &sql.Null[string]{V: m.DisplayName, Valid: m.DisplayName != ""},
		OrgRole:      &role,
		Status:       &status,
		JoinedAt:     &joined,
	}).Exec(ctx, pg.Bob(tx))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (dberrors.UserErrors.ErrUniqueUsersPkey.Is(pgErr) ||
		dberrors.UserErrors.ErrUniqueUsersIdpSubjectIdKey.Is(pgErr)) {
		return domain.ErrUserHasTenant
	}
	if err != nil {
		return fmt.Errorf("tenants.users: вставка: %w", err)
	}
	return nil
}

// Get возвращает участника организации контекста;
// domain.ErrMemberNotFound — его нет (в том числе он участник чужой
// организации: под политикой строка не видна).
func (MemberRepo) Get(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (domain.Member, error) {
	row, err := models.Users.Query(models.SelectWhere.Users.UserID.EQ(userID)).One(ctx, pg.Bob(tx))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Member{}, domain.ErrMemberNotFound
	}
	if err != nil {
		return domain.Member{}, fmt.Errorf("tenants.users: чтение: %w", err)
	}
	return domain.Member{
		TenantID:     row.TenantID,
		UserID:       row.UserID,
		IdPSubjectID: row.IdpSubjectID,
		Email:        row.Email.V,
		DisplayName:  row.DisplayName.V,
		Role:         domain.OrgRole(row.OrgRole),
		Status:       domain.MemberStatus(row.Status),
		JoinedAt:     row.JoinedAt.UTC(),
	}, nil
}

// ActiveEmailExists сообщает, есть ли в организации контекста активный
// участник с адресом email (адреса хранятся в нижнем регистре).
func (MemberRepo) ActiveEmailExists(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	ok, err := models.Users.Query(
		models.SelectWhere.Users.Email.EQ(email),
		models.SelectWhere.Users.Status.EQ(string(domain.MemberActive)),
	).Exists(ctx, pg.Bob(tx))
	if err != nil {
		return false, fmt.Errorf("tenants.users: поиск по адресу: %w", err)
	}
	return ok, nil
}
