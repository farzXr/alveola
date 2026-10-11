package port

import (
	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
	"alveola/internal/tenant/domain"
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

// Топик и тип события «занятое ресурса достигло порога предупреждения»
// (06-data-contracts.md, раздел 3.7d; FR-12, 14-pricing-model.md, раздел
// 4; R1.6.5). Производители — модули, которые считают своё занятое в
// транзакции создания объекта под блокировкой предела: Device Identity
// (устройства — привязка и перепривязка), Monitoring & Rules (правила на
// устройство), Tenant Management (пользователи — приглашение). Каждый
// пишет событие в свою исходящую таблицу в той же транзакции; потребитель
// — Notifications (письмо владельцам, шаблон QUOTA_WARNING). Ключ —
// tenant_id.
const (
	TopicUsageThresholdReached     = "usage.threshold.reached.v1"
	EventTypeUsageThresholdReached = "alveola.usage.v1.UsageThresholdReached"
)

// Ресурсы события порога (значения resource; перечень схемы QuotaProblem
// контракта и rules — предел правил на устройство).
const (
	UsageResourceDevices = "devices"
	UsageResourceRules   = "rules"
	UsageResourceUsers   = "users"
)

// UsageThresholdReached — тело события usage.threshold.reached: создание
// объекта перевело занятое ресурса через порог предупреждения (80 %
// предела, FR-12) — до создания порог не был достигнут, после — достигнут.
// Повторное создание выше порога события не даёт; опустившись ниже и
// пересёкши порог снова — даёт.
type UsageThresholdReached struct {
	TenantID uuid.UUID `json:"tenant_id"`
	// Resource — devices, rules или users.
	Resource string `json:"resource"`
	// Current, Limit — занятое после создания и предел.
	Current int32 `json:"current"`
	Limit   int32 `json:"limit"`
	// DeviceID — устройство предела правил (rules); nil у остальных.
	DeviceID  *uuid.UUID    `json:"device_id"`
	ReachedAt msgbus.Millis `json:"reached_at"`
}

// WarningCrossed — создание одного объекта перевело занятое ресурса с
// пределом limit из before в before+1 через порог предупреждения
// (domain.Usage.NearLimit: целочисленно, 8 из 10 — ровно 80 %).
func WarningCrossed(before, limit int32) bool {
	near := func(n int32) bool { return domain.Usage{Current: n, Limit: limit}.NearLimit() }
	return !near(before) && near(before+1)
}
