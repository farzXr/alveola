package domain

import (
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Ошибки участников (00-conventions.md, раздел 8).
var (
	// ErrInvalidEmail — адрес владельца не разбирается как адрес почты.
	ErrInvalidEmail = errors.New("tenant: неверный адрес электронной почты")
	// ErrUserHasTenant — пользователь уже состоит в организации: токен
	// несёт одну организацию, и участник одной организации не может
	// зарегистрировать или вступить во вторую (USERS.user_id — первичный
	// ключ, 06-data-contracts.md, раздел 4.1).
	ErrUserHasTenant = errors.New("tenant: пользователь уже состоит в организации")
	// ErrNotOwner — действие доступно только владельцу организации.
	ErrNotOwner = errors.New("tenant: пользователь не владелец организации")
	// ErrMemberNotFound — участника нет в организации контекста.
	ErrMemberNotFound = errors.New("tenant: участник не найден")
	// ErrInvalidRole — роль не из перечня alveola.common.v1.OrgRole.
	ErrInvalidRole = errors.New("tenant: неизвестная роль организации")
	// ErrLastOwner — операция оставила бы организацию без владельца
	// (FR-50, US-210): последнего Owner нельзя исключить или понизить.
	ErrLastOwner = errors.New("tenant: последнего владельца нельзя исключить или понизить")
)

// OrgRole — роль уровня организации; значения —
// alveola.common.v1.OrgRole без префикса.
type OrgRole string

// Роли организации (BR-28; SA/10-role-policy.md).
const (
	RoleOwner    OrgRole = "OWNER"
	RoleAdmin    OrgRole = "ADMIN"
	RoleOperator OrgRole = "OPERATOR"
	RoleViewer   OrgRole = "VIEWER"
)

// OrgRoles — все роли организации в порядке перечисления контракта.
var OrgRoles = []OrgRole{RoleOwner, RoleAdmin, RoleOperator, RoleViewer}

// Valid сообщает, что роль — из перечня OrgRoles.
func (r OrgRole) Valid() bool {
	for _, known := range OrgRoles {
		if r == known {
			return true
		}
	}
	return false
}

// Rank — старшинство роли организации: каждая следующая роль включает
// права предыдущей (authorization-model.md, раздел 1); пустая — 0.
// Нужно, чтобы отличить понижение (отзыв прав) от повышения (R1.3.11).
func (r OrgRole) Rank() int {
	switch r {
	case RoleOwner:
		return 4
	case RoleAdmin:
		return 3
	case RoleOperator:
		return 2
	case RoleViewer:
		return 1
	default:
		return 0
	}
}

// ParseOrgRole разбирает роль без учёта регистра: «admin» (OpenAPI) и
// «ADMIN» (хранилище, gRPC) — одно значение.
func ParseOrgRole(s string) (OrgRole, error) {
	r := OrgRole(strings.ToUpper(strings.TrimSpace(s)))
	if !r.Valid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidRole, s)
	}
	return r, nil
}

// MemberStatus — состояние участника; значения —
// alveola.tenant.v1.MembershipStatus без префикса.
type MemberStatus string

// Состояния участника.
const (
	MemberInvited MemberStatus = "INVITED"
	MemberActive  MemberStatus = "ACTIVE"
	// MemberRemoved — исключён; персональные данные затёрты (10e/08,
	// anonymizationRule).
	MemberRemoved MemberStatus = "REMOVED"
)

// Member — участник организации: строка tenants.users
// (06-data-contracts.md, раздел 4.1) и сообщение Membership.
type Member struct {
	TenantID uuid.UUID
	// UserID — пользователь платформы, он же учётная запись Keycloak (sub).
	UserID       uuid.UUID
	IdPSubjectID string
	// Email — в нижнем регистре. В хранилище открытым текстом не
	// попадает (FR-28c): там — SealedEmail, а Email заполняет прикладной
	// слой после расшифровки (и пуст у прочитанного без неё).
	Email       string
	SealedEmail SealedEmail
	DisplayName string
	Role        OrgRole
	Status      MemberStatus
	JoinedAt    time.Time
}

// AccountEmailField — метка поля адреса учётной записи (crypto.Field) у
// участников и приглашений: одна на обе таблицы, поэтому имитовставка
// адреса приглашения сравнивается с имитовставкой адреса участника
// (FR-28c, R0.10.8). Изменение метки делает нечитаемыми все сохранённые
// адреса.
const AccountEmailField = "alveola.account-email.v1"

// SealedEmail — адрес почты в хранилище (FR-28c; US-611): шифротекст
// ключом организации и имитовставка с ключом платформы — для поиска
// («есть ли участник с этим адресом») и уникальности действующего
// приглашения на адрес. Пустой — адреса нет (исключённый участник).
type SealedEmail struct {
	Ciphertext []byte
	MAC        []byte
}

// NormalizeEmail проверяет адрес и приводит его к нижнему регистру: адрес
// сравнивается при приглашении и регистрации (R0.4.7), а регистр в нём
// значения не имеет. Отображаемое имя («Иван <a@b>») адресом не
// считается.
func NormalizeEmail(s string) (string, error) {
	s = strings.TrimSpace(s)
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s {
		return "", ErrInvalidEmail
	}
	return strings.ToLower(s), nil
}

// NewOwner — владелец организации tenantID, зарегистрировавший её
// (FR-1): активный участник с ролью OWNER.
func NewOwner(tenantID, userID uuid.UUID, email, displayName string, now time.Time) (Member, error) {
	e, err := NormalizeEmail(email)
	if err != nil {
		return Member{}, err
	}
	return Member{
		TenantID: tenantID, UserID: userID, IdPSubjectID: userID.String(),
		Email: e, DisplayName: strings.TrimSpace(displayName),
		Role: RoleOwner, Status: MemberActive, JoinedAt: now.UTC(),
	}, nil
}

// NewInvitedMember — участник, принявший приглашение inv (FR-7): учётная
// запись userID (sub токена) с адресом email, роль — из приглашения,
// активен с момента now. Принять приглашение может только учётная запись
// с адресом приглашения: прикладной слой сверяет имитовставки адресов
// (адрес приглашения хранится только шифротекстом, FR-28c), поэтому адрес
// участника — проверенный адрес учётной записи.
func NewInvitedMember(inv Invitation, userID uuid.UUID, email, displayName string, now time.Time) Member {
	return Member{
		TenantID: inv.TenantID, UserID: userID, IdPSubjectID: userID.String(),
		Email: email, DisplayName: strings.TrimSpace(displayName),
		Role: inv.Role, Status: MemberActive, JoinedAt: now.UTC(),
	}
}

// Remove — участник исключён: состояние REMOVED, а персональные данные
// затёрты — почта и отображаемое имя (10e/08, anonymizationRule:
// исключение — анонимизация, а не смена состояния). Идентификатор,
// организация, роль на момент исключения и отметка вступления остаются:
// на идентификатор ссылается журнал аудита.
func (m *Member) Remove() {
	m.Status = MemberRemoved
	m.Email = ""
	m.SealedEmail = SealedEmail{}
	m.DisplayName = ""
}

// KeepsOwner проверяет правило последнего владельца (FR-50; 10e/08,
// lastOwnerRule): участник с ролью current получает роль next (пусто —
// исключается) при owners действующих владельцах организации. Отказ —
// если это владелец, он перестаёт им быть, а других владельцев нет.
func KeepsOwner(current, next OrgRole, owners int) error {
	if current == RoleOwner && next != RoleOwner && owners <= 1 {
		return ErrLastOwner
	}
	return nil
}
