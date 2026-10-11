package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stephenafamo/bob/dialect/psql/sm"

	"alveola/internal/platform/pg"
	"alveola/internal/tenant/adapter/repo/dberrors"
	"alveola/internal/tenant/adapter/repo/models"
	"alveola/internal/tenant/app/members"
	"alveola/internal/tenant/domain"
)

// InvitationRepo — приглашения в tenants.invitations. Кроме
// FindByTokenHash, методы работают в транзакции вызывающего с контекстом
// организации (InTenantTx): организация аргументом не передаётся
// (10e/12-repository.puml, noTenantArgRule).
type InvitationRepo struct{}

var _ members.Invitations = InvitationRepo{}

// NewInvitationRepo возвращает репозиторий.
func NewInvitationRepo() InvitationRepo { return InvitationRepo{} }

// pendingEmailKey — частичный уникальный индекс действующих приглашений
// на адрес — по имитовставке адреса (0100802, R0.10.8). Bob порождает
// ошибки только для ограничений, а не для индексов, поэтому имя
// сверяется здесь.
const pendingEmailKey = "invitations_pending_email_hmac_key"

// Insert добавляет приглашение. Действующее приглашение на тот же адрес
// в организации — domain.ErrInvitationExists.
func (InvitationRepo) Insert(ctx context.Context, tx pgx.Tx, inv domain.Invitation) error {
	role, status, expires := string(inv.Role), string(inv.Status), inv.ExpiresAt.UTC()
	_, err := models.Invitations.Insert(&models.InvitationSetter{
		InvitationID:    &inv.ID,
		TenantID:        &inv.TenantID,
		EmailCiphertext: nullBytes(inv.SealedEmail.Ciphertext),
		EmailHmac:       nullBytes(inv.SealedEmail.MAC),
		Role:            &role,
		TokenHash:       &inv.TokenHash,
		InvitedByUserID: &inv.InvitedBy,
		Status:          &status,
		ExpiresAt:       &expires,
	}).Exec(ctx, pg.Bob(tx))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == pendingEmailKey {
		return domain.ErrInvitationExists
	}
	if errors.As(err, &pgErr) && dberrors.InvitationErrors.ErrUniqueInvitationsTokenHashKey.Is(pgErr) {
		// Совпадение хеша токена с 256 битами случайности — отказ
		// источника случайности, а не штатный случай.
		return fmt.Errorf("tenants.invitations: повтор хеша токена: %w", err)
	}
	if err != nil {
		return fmt.Errorf("tenants.invitations: вставка: %w", err)
	}
	return nil
}

// ExpireStale переводит в EXPIRED действующие по хранилищу приглашения
// на адрес с имитовставкой mac со сроком, истёкшим к now: иначе
// частичный уникальный индекс не дал бы пригласить адрес повторно после
// истечения.
func (InvitationRepo) ExpireStale(ctx context.Context, tx pgx.Tx, mac []byte, now time.Time) error {
	if _, err := tx.Exec(ctx, `
		UPDATE tenants.invitations SET status = 'EXPIRED'
		WHERE email_hmac = $1 AND status = 'PENDING' AND expires_at <= $2`, mac, now); err != nil {
		return fmt.Errorf("tenants.invitations: истечение срока: %w", err)
	}
	return nil
}

// FindByTokenHash — идентификатор и организация действующего приглашения
// с хешем токена hash. Выполняется в транзакции под ролью
// alveola_invitation_reader (И-5): контекста организации у принимающего
// нет, а политика роли показывает только действующие непросроченные
// приглашения. Роли выданы пять колонок, поэтому — SQL-строкой с явным
// перечнем (модель Bob читала бы все колонки и получила бы отказ в
// правах). Нет такого — domain.ErrInvitationNotFound.
func (InvitationRepo) FindByTokenHash(ctx context.Context, tx pgx.Tx, hash string) (id, tenantID uuid.UUID, err error) {
	err = tx.QueryRow(ctx, `
		SELECT invitation_id, tenant_id FROM tenants.invitations WHERE token_hash = $1`, hash).Scan(&id, &tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, uuid.Nil, domain.ErrInvitationNotFound
	}
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("tenants.invitations: поиск по токену: %w", err)
	}
	return id, tenantID, nil
}

// GetForUpdate — приглашение id организации контекста с блокировкой
// строки до конца транзакции: два одновременных приёма одного токена
// выполняются по очереди, и второй видит уже принятое приглашение.
// Нет такого — domain.ErrInvitationNotFound.
func (InvitationRepo) GetForUpdate(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Invitation, error) {
	row, err := models.Invitations.Query(
		models.SelectWhere.Invitations.InvitationID.EQ(id),
		sm.ForUpdate(),
	).One(ctx, pg.Bob(tx))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Invitation{}, domain.ErrInvitationNotFound
	}
	if err != nil {
		return domain.Invitation{}, fmt.Errorf("tenants.invitations: чтение: %w", err)
	}
	return invitation(row), nil
}

// MarkAccepted отмечает приглашение id принятым в момент at.
func (InvitationRepo) MarkAccepted(ctx context.Context, tx pgx.Tx, id uuid.UUID, at time.Time) error {
	tag, err := tx.Exec(ctx, `
		UPDATE tenants.invitations SET status = 'ACCEPTED', accepted_at = $2
		WHERE invitation_id = $1 AND status = 'PENDING'`, id, at.UTC())
	if err != nil {
		return fmt.Errorf("tenants.invitations: принятие: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrInvitationNotFound
	}
	return nil
}

// Revoke отзывает действующее по хранилищу приглашение id (в том числе
// просроченное). Нет такого — domain.ErrInvitationNotFound.
func (InvitationRepo) Revoke(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	tag, err := tx.Exec(ctx, `
		UPDATE tenants.invitations SET status = 'REVOKED'
		WHERE invitation_id = $1 AND status = 'PENDING'`, id)
	if err != nil {
		return fmt.Errorf("tenants.invitations: отзыв: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrInvitationNotFound
	}
	return nil
}

// List — приглашения организации контекста с идентификатором больше
// f.After в порядке создания, не больше f.Limit. Фильтр по состоянию —
// по состоянию на момент f.Now (domain.Invitation.EffectiveStatus):
// просроченное действующее приглашение — истёкшее. SQL-строкой: условие
// собирается из перечня состояний и видно на ревью целиком.
func (InvitationRepo) List(ctx context.Context, tx pgx.Tx, f members.InvitationFilter) ([]domain.Invitation, error) {
	args := []any{f.After}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	now := ""
	nowArg := func() string {
		if now == "" {
			now = arg(f.Now)
		}
		return now
	}
	var conds []string
	for _, st := range f.Statuses {
		switch st {
		case domain.InvitationPending:
			conds = append(conds, `(status = 'PENDING' AND expires_at > `+nowArg()+`)`)
		case domain.InvitationExpired:
			conds = append(conds, `(status = 'EXPIRED' OR (status = 'PENDING' AND expires_at <= `+nowArg()+`))`)
		case domain.InvitationAccepted, domain.InvitationRevoked:
			conds = append(conds, `status = `+arg(string(st)))
		}
	}
	where := ""
	if len(conds) > 0 {
		where = " AND (" + strings.Join(conds, " OR ") + ")"
	}
	rows, err := tx.Query(ctx, `
		SELECT invitation_id, tenant_id, email_ciphertext, email_hmac, role, token_hash, invited_by_user_id, status,
		       expires_at, accepted_at
		FROM tenants.invitations
		WHERE invitation_id > $1`+where+`
		ORDER BY invitation_id
		LIMIT `+arg(f.Limit), args...)
	if err != nil {
		return nil, fmt.Errorf("tenants.invitations: перечень: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Invitation, error) {
		var m models.Invitation
		if err := r.Scan(&m.InvitationID, &m.TenantID, &m.EmailCiphertext, &m.EmailHmac, &m.Role, &m.TokenHash, &m.InvitedByUserID,
			&m.Status, &m.ExpiresAt, &m.AcceptedAt); err != nil {
			return domain.Invitation{}, err
		}
		return invitation(&m), nil
	})
	if err != nil {
		return nil, fmt.Errorf("tenants.invitations: перечень: %w", err)
	}
	return list, nil
}

func invitation(row *models.Invitation) domain.Invitation {
	return domain.Invitation{
		ID:          row.InvitationID,
		TenantID:    row.TenantID,
		SealedEmail: domain.SealedEmail{Ciphertext: row.EmailCiphertext.V, MAC: row.EmailHmac.V},
		Role:        domain.OrgRole(row.Role),
		TokenHash:   row.TokenHash,
		InvitedBy:   row.InvitedByUserID,
		Status:      domain.InvitationStatus(row.Status),
		ExpiresAt:   row.ExpiresAt.UTC(),
		AcceptedAt:  fromNull(row.AcceptedAt),
	}
}
