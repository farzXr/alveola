package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Ошибки приглашений (00-conventions.md, раздел 8).
var (
	// ErrInvitationNotFound — приглашения нет, оно чужое, истекло, отозвано
	// или уже принято, либо токен неверен. Причины для клиента неразличимы
	// (acceptInvitation: различие подтверждало бы существование
	// приглашения; FR-51 — для приглашения чужой организации).
	ErrInvitationNotFound = errors.New("tenant: приглашение не найдено")
	// ErrInvitationExists — на адрес уже действует приглашение в эту
	// организацию (06-data-contracts.md, раздел 4.1.1: частичный
	// уникальный индекс по действующим приглашениям).
	ErrInvitationExists = errors.New("tenant: на адрес уже действует приглашение")
	// ErrAlreadyMember — адрес принадлежит участнику организации.
	ErrAlreadyMember = errors.New("tenant: адрес принадлежит участнику организации")
	// ErrOwnerRoleRequiresOwner — роль OWNER выдаёт и отзывает только
	// владелец: повышение прав — явное действие Owner (10e/08,
	// defaultRole; SA/10-role-policy.md: администратор не может повысить
	// себя).
	ErrOwnerRoleRequiresOwner = errors.New("tenant: роль владельца назначает только владелец")
)

// InvitationTTL — срок действия приглашения. Комплект срока не задаёт;
// решение реализации R0.4.7: неделя — достаточно, чтобы приглашённый
// увидел письмо после выходных или отпуска, и не дольше, чем ссылка,
// пересланная по ошибке, остаётся пригодной.
const InvitationTTL = 7 * 24 * time.Hour

// InvitationStatus — состояние приглашения; значения —
// alveola.tenant.v1.InvitationStatus без префикса.
type InvitationStatus string

// Состояния приглашения.
const (
	InvitationPending  InvitationStatus = "PENDING"
	InvitationAccepted InvitationStatus = "ACCEPTED"
	// InvitationExpired — срок истёк. В хранилище состояние переводится
	// при повторном приглашении на тот же адрес; до этого действующее по
	// хранилищу, но просроченное приглашение отображается истёкшим
	// (EffectiveStatus).
	InvitationExpired InvitationStatus = "EXPIRED"
	InvitationRevoked InvitationStatus = "REVOKED"
)

// Invitation — приглашение в организацию: строка tenants.invitations
// (06-data-contracts.md, раздел 4.1) и сообщение Invitation (10e/08).
// Токена здесь нет: хранится только его хеш.
type Invitation struct {
	ID       uuid.UUID
	TenantID uuid.UUID
	// Email — в нижнем регистре; в хранилище — только SealedEmail
	// (FR-28c), как у участника.
	Email       string
	SealedEmail SealedEmail
	Role        OrgRole
	TokenHash   string
	InvitedBy   uuid.UUID
	Status      InvitationStatus
	ExpiresAt   time.Time
	// AcceptedAt — момент принятия; нулевое — не принято.
	AcceptedAt time.Time
}

// NewInvitation — приглашение адреса email с ролью role в организацию
// tenantID от участника invitedBy, действующее InvitationTTL от now.
// Роль не указана — VIEWER (принцип наименьших привилегий, 10e/08,
// defaultRole).
func NewInvitation(id, tenantID uuid.UUID, email string, role OrgRole, invitedBy uuid.UUID,
	tokenHash string, now time.Time) (Invitation, error) {
	e, err := NormalizeEmail(email)
	if err != nil {
		return Invitation{}, err
	}
	if role == "" {
		role = RoleViewer
	}
	if !role.Valid() {
		return Invitation{}, fmt.Errorf("%w: %q", ErrInvalidRole, role)
	}
	return Invitation{
		ID: id, TenantID: tenantID, Email: e, Role: role, TokenHash: tokenHash,
		InvitedBy: invitedBy, Status: InvitationPending, ExpiresAt: now.UTC().Add(InvitationTTL),
	}, nil
}

// EffectiveStatus — состояние в момент now: действующее по хранилищу
// приглашение со сроком, истёкшим к now, — истёкшее.
func (i Invitation) EffectiveStatus(now time.Time) InvitationStatus {
	if i.Status == InvitationPending && !now.Before(i.ExpiresAt) {
		return InvitationExpired
	}
	return i.Status
}

// Acceptable — приглашение можно принять в момент now.
func (i Invitation) Acceptable(now time.Time) bool {
	return i.EffectiveStatus(now) == InvitationPending
}

// tokenBytes — длина токена: 256 бит случайности, перебор исключён.
const tokenBytes = 32

// NewInvitationToken порождает токен приглашения из источника
// случайности r (crypto/rand.Reader; nil — он же) и его хеш для
// хранения. Токен — base64url без дополнения (43 символа): он входит в
// путь ссылки /invitations/{token} (контракт: не короче 32 символов).
func NewInvitationToken(r io.Reader) (token, hash string, err error) {
	if r == nil {
		r = rand.Reader
	}
	b := make([]byte, tokenBytes)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", "", fmt.Errorf("tenant: токен приглашения: %w", err)
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashInvitationToken(token), nil
}

// HashInvitationToken — хеш токена в виде колонки token_hash:
// шестнадцатеричная запись SHA-256. Соль не нужна: у токена 256 бит
// случайности, словаря для него нет.
func HashInvitationToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// CanGrant проверяет, что участник с ролью actor может назначить роль
// role (при приглашении) либо изменить роль участника с ролью current
// (current пусто — участника ещё нет): роль OWNER назначает и отзывает
// только владелец. Право управлять участниками вообще проверяет движок
// авторизации до вызова (organization.administer, решение Р-5); здесь —
// инвариант модели ролей, а не повторная проверка права: без него
// администратор, которому Р-5 даёт выдачу ролей, назначил бы владельцем
// себя (SA/10-role-policy.md, матрица операций, пояснение к строкам
// «Изменение роли и исключение участника»).
func CanGrant(actor, current, role OrgRole) error {
	if actor == RoleOwner {
		return nil
	}
	if role == RoleOwner || current == RoleOwner {
		return ErrOwnerRoleRequiresOwner
	}
	return nil
}
