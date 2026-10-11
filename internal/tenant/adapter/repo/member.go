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
	"github.com/stephenafamo/bob/dialect/psql"
	"github.com/stephenafamo/bob/dialect/psql/sm"

	"alveola/internal/platform/pg"
	"alveola/internal/tenant/adapter/repo/dberrors"
	"alveola/internal/tenant/adapter/repo/models"
	"alveola/internal/tenant/app/members"
	"alveola/internal/tenant/app/quota"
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
	_ quota.Counter        = MemberRepo{}
)

// NewMemberRepo возвращает репозиторий.
func NewMemberRepo() MemberRepo { return MemberRepo{} }

// Insert добавляет участника. Пользователь уже состоит в организации
// (своей или чужой: уникальный индекс видит и строки, скрытые политикой)
// — domain.ErrUserHasTenant.
func (MemberRepo) Insert(ctx context.Context, tx pgx.Tx, m domain.Member) error {
	status, joined := string(m.Status), m.JoinedAt.UTC()
	_, err := models.Users.Insert(&models.UserSetter{
		UserID:       &m.UserID,
		TenantID:     &m.TenantID,
		IdpSubjectID: &m.IdPSubjectID,
		// Адрес — только шифротекстом и имитовставкой (FR-28c, R0.10.8):
		// их готовит прикладной слой до транзакции.
		EmailCiphertext: nullBytes(m.SealedEmail.Ciphertext),
		EmailHmac:       nullBytes(m.SealedEmail.MAC),
		DisplayName:     &sql.Null[string]{V: m.DisplayName, Valid: m.DisplayName != ""},
		OrgRole:         nullRole(m.Role),
		Status:          &status,
		JoinedAt:        &joined,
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
	return member(row), nil
}

func member(row *models.User) domain.Member {
	return domain.Member{
		TenantID:     row.TenantID,
		UserID:       row.UserID,
		IdPSubjectID: row.IdpSubjectID,
		SealedEmail:  domain.SealedEmail{Ciphertext: row.EmailCiphertext.V, MAC: row.EmailHmac.V},
		DisplayName:  row.DisplayName.V,
		Role:         domain.OrgRole(row.OrgRole.V),
		Status:       domain.MemberStatus(row.Status),
		JoinedAt:     row.JoinedAt.UTC(),
	}
}

// ActiveEmailExists сообщает, есть ли в организации контекста активный
// участник с адресом, имитовставка которого — mac (FR-28c: поиск по
// имитовставке, открытого адреса в хранилище нет).
func (MemberRepo) ActiveEmailExists(ctx context.Context, tx pgx.Tx, mac []byte) (bool, error) {
	ok, err := models.Users.Query(
		models.SelectWhere.Users.EmailHmac.EQ(mac),
		models.SelectWhere.Users.Status.EQ(string(domain.MemberActive)),
	).Exists(ctx, pg.Bob(tx))
	if err != nil {
		return false, fmt.Errorf("tenants.users: поиск по адресу: %w", err)
	}
	return ok, nil
}

// UpdateRole сохраняет роль активного участника userID организации
// контекста; пустая роль — роли уровня организации нет (NULL, R1.3.6).
// Участника нет — domain.ErrMemberNotFound.
func (MemberRepo) UpdateRole(ctx context.Context, tx pgx.Tx, userID uuid.UUID, role domain.OrgRole) error {
	tag, err := tx.Exec(ctx, `
		UPDATE tenants.users SET org_role = $2 WHERE user_id = $1 AND status = 'ACTIVE'`, userID, *nullRole(role))
	if err != nil {
		return fmt.Errorf("tenants.users: смена роли: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrMemberNotFound
	}
	return nil
}

// Remove исключает активного участника userID организации контекста:
// состояние REMOVED, почта (шифротекст и имитовставка) и отображаемое имя
// затираются одним запросом
// (10e/08, removeFlow, шаги 2–3). Участника нет — domain.ErrMemberNotFound.
func (MemberRepo) Remove(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	tag, err := tx.Exec(ctx, `
		UPDATE tenants.users SET status = 'REMOVED', email_ciphertext = NULL, email_hmac = NULL, display_name = NULL
		WHERE user_id = $1 AND status = 'ACTIVE'`, userID)
	if err != nil {
		return fmt.Errorf("tenants.users: исключение: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrMemberNotFound
	}
	return nil
}

// List — активные участники организации контекста после after в порядке
// (joined_at, user_id), не больше limit. Ключ страницы — пара: отметки
// вступления совпадают у участников, принятых в одну микросекунду.
func (MemberRepo) List(ctx context.Context, tx pgx.Tx, after members.MemberCursor, limit int32) ([]domain.Member, error) {
	rows, err := models.Users.Query(
		models.SelectWhere.Users.Status.EQ(string(domain.MemberActive)),
		sm.Where(psql.Group(psql.Quote("joined_at"), psql.Quote("user_id")).GT(
			psql.Group(psql.Arg(after.JoinedAt), psql.Arg(after.UserID)))),
		sm.OrderBy(psql.Quote("joined_at")),
		sm.OrderBy(psql.Quote("user_id")),
		sm.Limit(limit),
	).All(ctx, pg.Bob(tx))
	if err != nil {
		return nil, fmt.Errorf("tenants.users: перечень: %w", err)
	}
	out := make([]domain.Member, 0, len(rows))
	for _, row := range rows {
		out = append(out, member(row))
	}
	return out, nil
}

// LockOwners блокирует до конца транзакции строки действующих владельцев
// организации контекста и возвращает их идентификаторы (правило
// последнего владельца, 10e/08, lastOwnerRule; индекс
// users_tenant_role_idx). Порядок блокировки — по user_id: две
// транзакции берут блокировки в одном порядке и не взаимоблокируются.
// Транзакция, дождавшаяся блокировки, получает строки в состоянии после
// фиксации конкурента: понижённый им владелец под условие уже не
// подпадает (READ COMMITTED перепроверяет условие у изменённой строки).
func (MemberRepo) LockOwners(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `
		SELECT user_id FROM tenants.users
		WHERE org_role = 'OWNER' AND status = 'ACTIVE'
		ORDER BY user_id
		FOR UPDATE`)
	if err != nil {
		return nil, fmt.Errorf("tenants.users: блокировка владельцев: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("tenants.users: блокировка владельцев: %w", err)
	}
	return ids, nil
}

// CountUsers — занятые места пользователей организации контекста
// (предел пользователей тарифа, FR-11a; R0.4.11): активные участники и
// действующие приглашения, не истёкшие к now. Просроченное приглашение в
// состоянии PENDING (его ещё не перевели в EXPIRED) места не занимает.
// Оба подсчёта — одним запросом, в одном снимке.
func (MemberRepo) CountUsers(ctx context.Context, tx pgx.Tx, now time.Time) (members, pending int, err error) {
	err = tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM tenants.users WHERE status = 'ACTIVE'),
		       (SELECT count(*) FROM tenants.invitations WHERE status = 'PENDING' AND expires_at > $1)`,
		now.UTC()).Scan(&members, &pending)
	if err != nil {
		return 0, 0, fmt.Errorf("tenants.users: подсчёт мест: %w", err)
	}
	return members, pending, nil
}

// ActiveRoles — relations.Members: роли активных участников организации
// контекста (источник истины отношений organization#<роль>@user, R1.3.4).
// Участник без роли уровня организации (R1.3.6) в перечень не входит:
// отношения с организацией у него нет.
func (MemberRepo) ActiveRoles(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]domain.OrgRole, error) {
	rows, err := tx.Query(ctx, `
		SELECT user_id, org_role FROM tenants.users WHERE status = 'ACTIVE' AND org_role IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("tenants.users: роли участников: %w", err)
	}
	out := map[uuid.UUID]domain.OrgRole{}
	var (
		id   uuid.UUID
		role string
	)
	_, err = pgx.ForEachRow(rows, []any{&id, &role}, func() error {
		out[id] = domain.OrgRole(role)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("tenants.users: роли участников: %w", err)
	}
	return out, nil
}

// nullRole — роль организации в колонке org_role: пустая — NULL (роли
// уровня организации нет, R1.3.6).
func nullRole(r domain.OrgRole) *sql.Null[string] {
	return &sql.Null[string]{V: string(r), Valid: r != ""}
}

// nullBytes — значение bytea для модели Bob: пустой срез — NULL.
func nullBytes(b []byte) *sql.Null[[]byte] { return &sql.Null[[]byte]{V: b, Valid: len(b) > 0} }
