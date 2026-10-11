package port

import (
	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
)

// События модуля (00-conventions.md, раздел 11.1): топики —
// 06-data-contracts.md, раздел 3, JSON-теги — имена полей схемы.

// Топик и тип события изменения участника (06-data-contracts.md, раздел
// 3: tenant.member.changed.v1, ключ — tenant_id). Avro-схему топика
// комплект не приводит; состав полей ниже — решение реализации R0.4.3:
// то, что нужно названным потребителям — Notifications (удаление каналов
// исключённого, R0.8), Gateway (сброс сессий и кэша решений при смене
// роли и исключении, R0.4.8) и Identity & Access (привязка учётной записи
// к организации и письмо подтверждения адреса при добавлении, R0.4.3).
const (
	TopicTenantMemberChanged     = "tenant.member.changed.v1"
	EventTypeTenantMemberChanged = "alveola.tenant.v1.TenantMemberChanged"
)

// MemberChangeKind — вид изменения участника.
type MemberChangeKind string

// Виды изменения участника.
const (
	// MemberAdded — участник добавлен: владелец при регистрации
	// организации (R0.4.3), приглашённый при принятии приглашения (R0.4.7).
	MemberAdded MemberChangeKind = "ADDED"
	// MemberRoleChanged — роль изменена (R0.4.8).
	MemberRoleChanged MemberChangeKind = "ROLE_CHANGED"
	// MemberRemoved — участник исключён (R0.4.8).
	MemberRemoved MemberChangeKind = "REMOVED"
	// MemberSiteRolesChanged — роли участника на площадках изменились
	// (выдача, замена, отзыв, удаление площадки; R1.3.6). Роль уровня
	// организации не меняется: org_role и previous_org_role равны.
	// Gateway сбрасывает кэш решений участника, сессии не завершает —
	// роли в токен не входят (06-data-contracts.md, раздел 3.7a:
	// перечисление MemberChangeKind расширено значением с умолчанием
	// UNKNOWN у прежних потребителей).
	MemberSiteRolesChanged MemberChangeKind = "SITE_ROLES_CHANGED"
)

// TenantMemberChanged — тело события tenant.member.changed.
type TenantMemberChanged struct {
	TenantID   uuid.UUID        `json:"tenant_id"`
	UserID     uuid.UUID        `json:"user_id"`
	ChangeKind MemberChangeKind `json:"change_kind"`
	// OrgRole — роль после изменения (у исключённого — роль на момент
	// исключения).
	OrgRole OrgRole `json:"org_role"`
	// PreviousOrgRole — роль до изменения; nil — участник добавлен.
	PreviousOrgRole *OrgRole `json:"previous_org_role"`
	// Revoked — изменение сужает права участника: исключение, понижение
	// или снятие роли организации, отзыв или понижение роли на площадке,
	// удаление площадки с его ролью (R1.3.11). По нему Gateway ставит
	// метку отзыва и измеряет окно отзыва прав (07-slo-catalog.md,
	// раздел 5).
	Revoked   bool          `json:"revoked"`
	ChangedAt msgbus.Millis `json:"changed_at"`
}

// Топик и тип события смены статуса организации (06-data-contracts.md,
// раздел 3: tenant.status.changed.v1, ключ — tenant_id; потребители —
// Device Identity, денормализация devices.tenant_status, И-4, и
// Notifications). Avro-схему комплект не приводит; состав полей —
// решение реализации R0.4.4.
const (
	TopicTenantStatusChanged     = "tenant.status.changed.v1"
	EventTypeTenantStatusChanged = "alveola.tenant.v1.TenantStatusChanged"
)

// TenantStatusChanged — тело события tenant.status.changed.
type TenantStatusChanged struct {
	TenantID       uuid.UUID     `json:"tenant_id"`
	Status         Status        `json:"status"`
	PreviousStatus Status        `json:"previous_status"`
	Plan           Plan          `json:"plan"`
	ChangedAt      msgbus.Millis `json:"changed_at"`
}
