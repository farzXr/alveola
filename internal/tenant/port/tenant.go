package port

import (
	"context"
	"time"

	"github.com/google/uuid"

	"alveola/internal/tenant/domain"
)

// Tenant — входящий порт модуля: alveola.tenant.v1.TenantService
// (00-conventions.md, раздел 2.2). На R0–R1 его реализует
// internal/tenant/app.Service внутри процесса, на R2 — gRPC-клиент того
// же сервиса; вызывающий код разницы не видит.
//
// Объявлены только реализованные методы. Остальные RPC сервиса
// (квоты, участники, площадки, подписка) добавляются задачами, которые
// их реализуют: метод, отвечающий «не реализовано», был бы ловушкой для
// вызывающего, а не частью контракта.
type Tenant interface {
	// CreateTenant создаёт организацию. С владельцем (OwnerUserID) —
	// регистрация пользователем (createOrganization, FR-1, R0.4.3):
	// пробный тариф, PENDING_VERIFICATION до подтверждения адреса
	// владельца; без владельца — служебная команда alveola tenant create.
	// Пользователь, уже состоящий в организации, — apperr.Conflict.
	CreateTenant(ctx context.Context, req CreateTenantRequest) (CreateTenantResponse, error)
	// ConfirmOwnerEmail переводит организацию из PENDING_VERIFICATION в
	// TRIAL, когда адрес владельца подтверждён (FR-5). Не владелец —
	// apperr.Forbidden; организация в другом статусе не меняется.
	ConfirmOwnerEmail(ctx context.Context, req ConfirmOwnerEmailRequest) (ConfirmOwnerEmailResponse, error)
	// GetEffectiveScope — роль пользователя в организации и его роли на
	// площадках (R1.3.6). ТОЛЬКО ДЛЯ ОТОБРАЖЕНИЯ (GET /me): решение о
	// доступе принимает platform/authz (tenant.proto).
	GetEffectiveScope(ctx context.Context, req GetEffectiveScopeRequest) (GetEffectiveScopeResponse, error)
	// GetTenant возвращает организацию. Чужая и несуществующая
	// организация неразличимы: apperr.NotFound (FR-51).
	GetTenant(ctx context.Context, req GetTenantRequest) (GetTenantResponse, error)
	// ListTenants — организации платформы постранично в порядке
	// идентификаторов для консоли поддержки (FR-32, US-701; R1.4.1): только
	// метаданные реестра — название, тариф, статус, дата создания, — без
	// участников и данных организации (BR-25). Перебор поперёк организаций
	// — под ролью alveola_tenant_scanner (строка И-6 реестра служебных
	// доступов). Вызывающий — только Gateway консоли поддержки: без
	// SupportOperatorID — apperr.Invalid.
	ListTenants(ctx context.Context, req ListTenantsRequest) (ListTenantsResponse, error)
	// BlockTenant — административная блокировка за нарушение условий
	// использования (FR-33, US-703; R1.4.3): статус BLOCKED_ADMIN,
	// основание — Tenant.status_reason, событие tenant.status.changed в той
	// же транзакции. Доступ организации закрыт, кроме выгрузки данных
	// (Gateway, tenantctx). Уже заблокированная — без изменений; ожидающая
	// удаления — apperr.Conflict; нет организации — apperr.NotFound. Без
	// SupportOperatorID и основания — apperr.Invalid: метод вызывает только
	// консоль поддержки, автоматика (неоплата) приостанавливает другим
	// методом (FR-43, 10j/10).
	BlockTenant(ctx context.Context, req BlockTenantRequest) (BlockTenantResponse, error)
	// UnblockTenant снимает административную блокировку решением
	// сотрудника (FR-33a): организация возвращается в статус до
	// блокировки (истёкший за время блокировки пробный период —
	// PENDING_PAYMENT). Не заблокированная администратором —
	// apperr.Conflict: приостановка за неоплату снимается оплатой.
	UnblockTenant(ctx context.Context, req UnblockTenantRequest) (UnblockTenantResponse, error)
	// GetPlanLimits возвращает ЭФФЕКТИВНЫЕ пределы тарифа организации —
	// с учётом неистёкшего индивидуального расширения (решение Р-11).
	GetPlanLimits(ctx context.Context, req GetPlanLimitsRequest) (GetPlanLimitsResponse, error)
	// InviteUser приглашает адрес в организацию с ролью (FR-7, FR-8):
	// приглашение со сроком InvitationTTL и письмо со ссылкой через
	// службу доставки (notifications.requested). Действующее приглашение
	// на адрес и адрес участника — apperr.Conflict; роль OWNER от не
	// владельца — apperr.Forbidden.
	InviteUser(ctx context.Context, req InviteUserRequest) (InviteUserResponse, error)
	// AcceptInvitation принимает приглашение по токену: пользователь
	// становится активным участником с ролью приглашения. Неверный,
	// истёкший, отозванный и принятый токен, а также адрес учётной записи,
	// отличный от адреса приглашения, — apperr.NotFound (неразличимо);
	// пользователь уже состоит в организации — apperr.Conflict.
	AcceptInvitation(ctx context.Context, req AcceptInvitationRequest) (AcceptInvitationResponse, error)
	// RevokeInvitation отзывает действующее приглашение; иного (чужого,
	// принятого, отозванного) нет — apperr.NotFound.
	RevokeInvitation(ctx context.Context, req RevokeInvitationRequest) (RevokeInvitationResponse, error)
	// ListInvitations — приглашения организации постранично, новые
	// последними.
	ListInvitations(ctx context.Context, req ListInvitationsRequest) (ListInvitationsResponse, error)
	// ListMembers — активные участники организации постранично в порядке
	// вступления (FR-49).
	ListMembers(ctx context.Context, req ListMembersRequest) (ListMembersResponse, error)
	// AssignRole меняет роль активного участника (FR-8, FR-49): событие
	// tenant.member.changed (ROLE_CHANGED); новая роль действует со
	// следующего запроса участника. Пустая роль — снять роль уровня
	// организации: область действия — площадки с ролями (R1.3.6).
	// Участника нет — apperr.NotFound; роль
	// OWNER назначает и отзывает только владелец — иначе apperr.Forbidden;
	// понижение последнего владельца — apperr.Conflict (FR-50).
	AssignRole(ctx context.Context, req AssignRoleRequest) (AssignRoleResponse, error)
	// RemoveMember исключает участника (FR-49): состояние REMOVED,
	// персональные данные затёрты, событие tenant.member.changed
	// (REMOVED) — по нему учётная запись отключается у провайдера и
	// сессии завершаются. Участника нет — apperr.NotFound; исключить
	// владельца может только владелец — иначе apperr.Forbidden;
	// последнего владельца — никто: apperr.Conflict (FR-50).
	RemoveMember(ctx context.Context, req RemoveMemberRequest) (RemoveMemberResponse, error)
	// GetSubscription — подписка организации (FR-39). До оплаты (R3) —
	// тариф и состояние организации: пробный период с его границами,
	// ожидание оплаты и т. д. (domain.SubscriptionOf). Право читать
	// подписку — только у Owner (FR-9): его проверяет вызывающий
	// (Gateway, authz organization.manage_billing). Организации нет —
	// apperr.NotFound.
	GetSubscription(ctx context.Context, req GetSubscriptionRequest) (GetSubscriptionResponse, error)
	// GetUsageReport — использование ресурсов относительно пределов
	// тарифа (FR-11): устройства (занятое считает Device Identity,
	// решение Р-11), пользователи (участники и действующие приглашения),
	// площадки, предел правил на устройство и срок хранения. Порог
	// предупреждения (FR-12) — Usage.NearLimit. Организации нет —
	// apperr.NotFound.
	GetUsageReport(ctx context.Context, req GetUsageReportRequest) (GetUsageReportResponse, error)
	// CreateSite создаёт площадку (FR-53, R1.3.5) и отношение
	// site:S#organization@organization:T движка авторизации. Имя занято —
	// apperr.Conflict; исчерпан предел площадок тарифа —
	// apperr.QuotaExceeded с ресурсом sites (FR-11a).
	CreateSite(ctx context.Context, req CreateSiteRequest) (CreateSiteResponse, error)
	// RenameSite меняет имя и описание площадки (FR-53). Версия не
	// совпала с IfMatch — apperr.PreconditionFailed; площадки нет —
	// apperr.NotFound; имя занято — apperr.Conflict.
	RenameSite(ctx context.Context, req RenameSiteRequest) (RenameSiteResponse, error)
	// ListSites — площадки организации постранично по имени; с SiteIDs —
	// только эти (область действия роли площадки, FR-10a).
	ListSites(ctx context.Context, req ListSitesRequest) (ListSitesResponse, error)
	// GetSite — действующая площадка организации. Чужая, несуществующая и
	// архивированная неразличимы: apperr.NotFound (FR-51). Вызывается
	// Device Identity перед сохранением ссылки на площадку — замена
	// внешнему ключу между схемами (06-data-contracts.md, раздел 4.1.1).
	GetSite(ctx context.Context, req GetSiteRequest) (GetSiteResponse, error)
	// DeleteSite удаляет площадку без ссылок (FR-59): сначала архивирует
	// (новые ссылки запрещены), затем опрашивает Device Identity и
	// Monitoring & Rules; есть ссылки — архивация снимается и
	// apperr.Conflict с перечнем удерживающих ресурсов
	// (apperr.ReferencesOf), нет — строка и все отношения площадки в
	// движке удаляются.
	DeleteSite(ctx context.Context, req DeleteSiteRequest) (DeleteSiteResponse, error)
	// GrantSiteRole выдаёт активному участнику роль на действующей
	// площадке (FR-55, R1.3.6) либо заменяет прежнюю роль на ней:
	// строка tenants.user_site_roles, отношение site:S#<роль>@user:U и
	// tenant.member.changed (SITE_ROLES_CHANGED) — в одной транзакции.
	// Право выдавать — organization.administer — проверяет вызывающий
	// (решение Р-5). Роль OWNER — apperr.Invalid (FR-60); участника или
	// площадки нет — apperr.NotFound.
	GrantSiteRole(ctx context.Context, req GrantSiteRoleRequest) (GrantSiteRoleResponse, error)
	// RevokeSiteRole отзывает роль участника на площадке (FR-55) с
	// приоритетной записью удаления отношения. Роли нет — apperr.NotFound.
	RevokeSiteRole(ctx context.Context, req RevokeSiteRoleRequest) (RevokeSiteRoleResponse, error)
	// ListSiteRoles — роли одной площадки постранично в порядке выдачи (с
	// адресами участников) либо все роли пользователя. Ровно одно из
	// SiteID и UserID, иначе apperr.Invalid.
	ListSiteRoles(ctx context.Context, req ListSiteRolesRequest) (ListSiteRolesResponse, error)
	// DataRequests — заявки на выгрузку и удаление данных (R1.5.2,
	// datarequests.go).
	DataRequests
}

// Перечисления контракта. Объявлены в domain (00-conventions.md,
// раздел 6) и доступны через порт псевдонимами: другие модули
// импортируют только port.
type (
	Plan             = domain.Plan
	Status           = domain.Status
	Channel          = domain.Channel
	OrgRole          = domain.OrgRole
	MemberStatus     = domain.MemberStatus
	InvitationStatus = domain.InvitationStatus
	// SubscriptionStatus — состояние подписки (R0.4.10).
	SubscriptionStatus = domain.SubscriptionStatus
	// QuotaResource, Usage — ресурс с пределом тарифа и его
	// использование (R0.4.11–R0.4.12): Usage.NearLimit — порог
	// предупреждения 80 % (FR-12), Usage.Exhausted — предел достигнут.
	QuotaResource = domain.QuotaResource
	Usage         = domain.Usage
)

// Значения перечислений.
const (
	PlanTrial      = domain.PlanTrial
	PlanBasic      = domain.PlanBasic
	PlanPro        = domain.PlanPro
	PlanEnterprise = domain.PlanEnterprise

	StatusPendingVerification = domain.StatusPendingVerification
	StatusTrial               = domain.StatusTrial
	StatusActive              = domain.StatusActive
	StatusPendingPayment      = domain.StatusPendingPayment
	StatusSuspendedNonpayment = domain.StatusSuspendedNonpayment
	StatusBlockedAdmin        = domain.StatusBlockedAdmin
	StatusPendingDeletion     = domain.StatusPendingDeletion

	ChannelEmail = domain.ChannelEmail
	ChannelPush  = domain.ChannelPush
	ChannelSMS   = domain.ChannelSMS

	RoleOwner    = domain.RoleOwner
	RoleAdmin    = domain.RoleAdmin
	RoleOperator = domain.RoleOperator
	RoleViewer   = domain.RoleViewer

	// Состояния участника; имена с Status — MemberAdded и др. заняты
	// видами события tenant.member.changed (events.go).
	MemberStatusInvited = domain.MemberInvited
	MemberStatusActive  = domain.MemberActive
	MemberStatusRemoved = domain.MemberRemoved

	InvitationPending  = domain.InvitationPending
	InvitationAccepted = domain.InvitationAccepted
	InvitationExpired  = domain.InvitationExpired
	InvitationRevoked  = domain.InvitationRevoked

	SubscriptionTrial          = domain.SubscriptionTrial
	SubscriptionPendingPayment = domain.SubscriptionPendingPayment
	SubscriptionActive         = domain.SubscriptionActive
	SubscriptionPastDue        = domain.SubscriptionPastDue
	SubscriptionCancelled      = domain.SubscriptionCancelled

	QuotaDevices = domain.QuotaDevices
	QuotaUsers   = domain.QuotaUsers
	QuotaSites   = domain.QuotaSites
)

// TenantInfo — сообщение alveola.tenant.v1.Tenant. Индивидуальное
// расширение лимитов (custom_limit_override) наружу не отдаётся до
// задачи, которая его устанавливает (SetCustomLimitOverride): действующие
// пределы с его учётом возвращает GetPlanLimits.
type TenantInfo struct {
	TenantID uuid.UUID
	Name     string
	Plan     Plan
	Status   Status
	// CreatedAt — момент создания.
	CreatedAt time.Time
	// TrialEndsAt — окончание пробного периода; нулевое — не задано.
	TrialEndsAt time.Time
	// DeletionScheduledAt — плановое удаление данных; нулевое — нет.
	DeletionScheduledAt time.Time
	// StatusReason — основание текущего статуса: причина блокировки
	// сотрудником (BlockTenantRequest.reason, R1.4.3); пусто — нет.
	StatusReason string
}

// CreateTenantRequest — alveola.tenant.v1.CreateTenantRequest. Поле
// idempotency_key не перенесено: повтор регистрации отсекает
// идемпотентность Gateway (ключ Idempotency-Key), а повтор после неё —
// ключ users.user_id (пользователь уже в организации).
type CreateTenantRequest struct {
	Name string
	// Plan — тариф; пустой — PLAN_TRIAL (умолчание контракта). При
	// регистрации (OwnerUserID задан) допустим только PLAN_TRIAL.
	Plan Plan
	// OwnerEmail — адрес владельца (регистрация).
	OwnerEmail string
	// OwnerUserID — владелец: субъект токена регистрации; uuid.Nil —
	// служебное создание без владельца.
	OwnerUserID uuid.UUID
	// OwnerDisplayName — отображаемое имя владельца.
	OwnerDisplayName string
}

// CreateTenantResponse — alveola.tenant.v1.CreateTenantResponse.
type CreateTenantResponse struct {
	Tenant TenantInfo
}

// GetTenantRequest — alveola.tenant.v1.GetTenantRequest.
type GetTenantRequest struct {
	TenantID uuid.UUID
}

// GetTenantResponse — alveola.tenant.v1.GetTenantResponse.
type GetTenantResponse struct {
	Tenant TenantInfo
}

// ListTenantsRequest — alveola.tenant.v1.ListTenantsRequest.
type ListTenantsRequest struct {
	// SupportOperatorID — сотрудник платформы, запросивший перечень
	// (обязателен, FR-35): запись чтения в журнал аудита делает Gateway
	// консоли, а модуль отвергает вызов без оператора — перечень всех
	// организаций не выдаётся автоматике и клиентскому API.
	SupportOperatorID string
	// Statuses — отбор по статусам; пусто — все.
	Statuses []Status
	// Query — часть названия без учёта регистра либо идентификатор
	// организации целиком; пусто — без отбора.
	Query string
	// Cursor — непрозрачный курсор страницы (nextCursor предыдущей).
	Cursor string
	// Limit — размер страницы: 0 — 50, не больше 200.
	Limit int32
}

// TenantPage — alveola.tenant.v1.TenantPage.
type TenantPage struct {
	Tenants []TenantInfo
	// NextCursor — курсор следующей страницы; пусто — страница последняя.
	NextCursor string
}

// ListTenantsResponse — alveola.tenant.v1.ListTenantsResponse.
type ListTenantsResponse struct {
	Result TenantPage
}

// BlockTenantRequest — alveola.tenant.v1.BlockTenantRequest.
type BlockTenantRequest struct {
	TenantID uuid.UUID
	// Reason — основание, введённое сотрудником (FR-33).
	Reason string
	// SupportOperatorID — сотрудник платформы (обязателен, FR-35).
	SupportOperatorID string
}

// BlockTenantResponse — alveola.tenant.v1.BlockTenantResponse.
type BlockTenantResponse struct {
	Tenant TenantInfo
}

// UnblockTenantRequest — alveola.tenant.v1.UnblockTenantRequest.
type UnblockTenantRequest struct {
	TenantID          uuid.UUID
	Reason            string
	SupportOperatorID string
}

// UnblockTenantResponse — alveola.tenant.v1.UnblockTenantResponse.
type UnblockTenantResponse struct {
	Tenant TenantInfo
}

// ConfirmOwnerEmailRequest — alveola.tenant.v1.ConfirmOwnerEmailRequest.
type ConfirmOwnerEmailRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
}

// ConfirmOwnerEmailResponse — alveola.tenant.v1.ConfirmOwnerEmailResponse.
type ConfirmOwnerEmailResponse struct {
	Tenant TenantInfo
	// Confirmed — переход в TRIAL выполнен этим вызовом.
	Confirmed bool
}

// GetEffectiveScopeRequest — alveola.tenant.v1.GetEffectiveScopeRequest.
type GetEffectiveScopeRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
}

// EffectiveScope — alveola.tenant.v1.EffectiveScope.
type EffectiveScope struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	// OrgRole — роль уровня организации; пустая — роли нет (не участник
	// либо участник только с ролями на площадках, R1.3.6).
	OrgRole OrgRole
	// SiteGrants — роли на площадках (R1.3.6); пусто при пустой OrgRole —
	// доступа нет (10e/04, emptyScopeRule).
	SiteGrants []SiteRoleGrantInfo
	// OrgWide — область действия — организация целиком (роль уровня
	// организации).
	OrgWide bool
}

// GetEffectiveScopeResponse — alveola.tenant.v1.GetEffectiveScopeResponse.
type GetEffectiveScopeResponse struct {
	Scope EffectiveScope
}

// GetPlanLimitsRequest — alveola.tenant.v1.GetPlanLimitsRequest.
type GetPlanLimitsRequest struct {
	TenantID uuid.UUID
}

// GetPlanLimitsResponse — alveola.tenant.v1.GetPlanLimitsResponse.
type GetPlanLimitsResponse struct {
	Plan                 Plan
	DeviceLimit          int32
	RulesPerDeviceLimit  int32
	UserLimit            int32
	SiteLimit            int32
	HistoryRetentionDays int32
	AvailableChannels    []Channel
	SMSQuotaPerMonth     int32
	// LimitsOverridden — действует индивидуальное расширение.
	LimitsOverridden bool
	// OverrideExpiresAt — срок действующего расширения; нулевое — нет.
	OverrideExpiresAt time.Time
}

// PageRequest — alveola.common.v1.PageRequest: курсор и размер страницы
// (0 — по умолчанию 50, не более 200).
type PageRequest struct {
	Cursor string
	Limit  int32
}

// PageResponse — alveola.common.v1.PageResponse; пустой NextCursor —
// страница последняя.
type PageResponse struct {
	NextCursor string
}

// InvitationInfo — сообщение alveola.tenant.v1.Invitation. Status —
// состояние на момент чтения: просроченное действующее приглашение —
// InvitationExpired.
type InvitationInfo struct {
	InvitationID uuid.UUID
	TenantID     uuid.UUID
	Email        string
	Role         OrgRole
	Status       InvitationStatus
	ExpiresAt    time.Time
	// AcceptedAt — момент принятия; нулевое — не принято.
	AcceptedAt time.Time
}

// MembershipInfo — сообщение alveola.tenant.v1.Membership. DisplayName —
// поле 7, добавленное в tenant.proto задачей R0.4.8: перечень участников
// контракта (Member.displayName) показывает имя, а взять его Gateway
// больше негде.
type MembershipInfo struct {
	TenantID    uuid.UUID
	UserID      uuid.UUID
	Email       string
	DisplayName string
	Role        OrgRole
	Status      MemberStatus
	JoinedAt    time.Time
}

// InviteUserRequest — alveola.tenant.v1.InviteUserRequest. Поле
// idempotency_key не перенесено: повтор отсекает идемпотентность Gateway
// (Idempotency-Key), повтор после неё — уникальность действующего
// приглашения на адрес.
type InviteUserRequest struct {
	TenantID uuid.UUID
	Email    string
	// Role — пусто — VIEWER (принцип наименьших привилегий).
	Role            OrgRole
	InvitedByUserID uuid.UUID
}

// InviteUserResponse — alveola.tenant.v1.InviteUserResponse. Токена в
// ответе нет: он существует только в письме приглашённому.
type InviteUserResponse struct {
	Invitation InvitationInfo
}

// AcceptInvitationRequest — alveola.tenant.v1.AcceptInvitationRequest.
// Email и DisplayName — утверждения проверенного токена принимающего
// (поля 3 и 4 добавлены в tenant.proto задачей R0.4.7): приглашение
// адресовано адресу, и принять его может только учётная запись с этим
// адресом, иначе пересланная или перехваченная ссылка вводила бы в
// организацию постороннего.
type AcceptInvitationRequest struct {
	InvitationToken string
	// IdpSubjectID — sub токена; он же идентификатор пользователя.
	IdpSubjectID string
	Email        string
	DisplayName  string
	// AccountTenantID — организация, к которой уже привязана учётная запись
	// (утверждение tenant_id); uuid.Nil — не привязана. Учётная запись
	// входа через корпоративного провайдера привязана к его организации с
	// первого входа (R1.8.3) и принимает только её приглашения.
	AccountTenantID uuid.UUID
}

// AcceptInvitationResponse — alveola.tenant.v1.AcceptInvitationResponse.
type AcceptInvitationResponse struct {
	Membership MembershipInfo
}

// RevokeInvitationRequest — alveola.tenant.v1.RevokeInvitationRequest.
type RevokeInvitationRequest struct {
	InvitationID    uuid.UUID
	TenantID        uuid.UUID
	RevokedByUserID uuid.UUID
}

// RevokeInvitationResponse — alveola.tenant.v1.RevokeInvitationResponse.
type RevokeInvitationResponse struct {
	Revoked bool
}

// ListInvitationsRequest — alveola.tenant.v1.ListInvitationsRequest.
type ListInvitationsRequest struct {
	TenantID uuid.UUID
	// Statuses — фильтр по состоянию на момент чтения; пусто — все.
	Statuses []InvitationStatus
	Page     PageRequest
}

// ListInvitationsResponse — alveola.tenant.v1.ListInvitationsResponse.
type ListInvitationsResponse struct {
	Invitations []InvitationInfo
	Page        PageResponse
}

// ListMembersRequest — alveola.tenant.v1.ListMembersRequest.
type ListMembersRequest struct {
	TenantID uuid.UUID
	Cursor   string
	// Limit — 0 — по умолчанию 50, не более 200.
	Limit int32
}

// ListMembersResponse — alveola.tenant.v1.ListMembersResponse
// (MembershipList).
type ListMembersResponse struct {
	Members []MembershipInfo
	// NextCursor — пусто — страница последняя.
	NextCursor string
}

// AssignRoleRequest — alveola.tenant.v1.AssignRoleRequest.
type AssignRoleRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	Role     OrgRole
	// ChangedByUserID — кто меняет роль (BR-19): роль OWNER назначает и
	// отзывает только владелец.
	ChangedByUserID uuid.UUID
}

// AssignRoleResponse — alveola.tenant.v1.AssignRoleResponse.
type AssignRoleResponse struct {
	Membership MembershipInfo
}

// RemoveMemberRequest — alveola.tenant.v1.RemoveMemberRequest.
type RemoveMemberRequest struct {
	TenantID        uuid.UUID
	UserID          uuid.UUID
	RemovedByUserID uuid.UUID
}

// RemoveMemberResponse — alveola.tenant.v1.RemoveMemberResponse.
type RemoveMemberResponse struct {
	Removed bool
}

// GetSubscriptionRequest — alveola.tenant.v1.GetSubscriptionRequest.
type GetSubscriptionRequest struct {
	TenantID uuid.UUID
}

// SubscriptionInfo — сообщение alveola.tenant.v1.Subscription. Поля
// provider, provider_subscription_id, billed_device_count и
// grace_period_ends_at появятся с оплатой (R3): до неё их нечем
// заполнить.
type SubscriptionInfo struct {
	// SubscriptionID — до R3 — идентификатор организации: записи подписки
	// нет.
	SubscriptionID uuid.UUID
	TenantID       uuid.UUID
	Plan           Plan
	Status         SubscriptionStatus
	// PeriodStart, PeriodEnd — текущий период (пробный — для TRIAL и
	// PENDING_PAYMENT); нулевые — период не определён.
	PeriodStart time.Time
	PeriodEnd   time.Time
}

// GetSubscriptionResponse — alveola.tenant.v1.GetSubscriptionResponse.
type GetSubscriptionResponse struct {
	Subscription SubscriptionInfo
}

// GetUsageReportRequest — alveola.tenant.v1.GetUsageReportRequest.
type GetUsageReportRequest struct {
	TenantID uuid.UUID
}

// UsageReport — сообщение alveola.tenant.v1.UsageReport: пары
// «занято — предел» (device_count/device_limit, user_count/user_limit,
// site_count/site_limit) — значениями Usage. Правила считает Monitoring
// & Rules (решение Р-11; R0.7.1): предел — на устройство, поэтому
// занятое — наибольшее число правил на одном устройстве, а всего правил
// организации — справочно, пределом не является.
type UsageReport struct {
	TenantID uuid.UUID
	Plan     Plan
	// Devices — привязанные устройства (Device Identity, CountDevices).
	Devices Usage
	// Users — участники и действующие приглашения (R0.4.11).
	Users Usage
	// PendingInvitations — действующие приглашения среди Users.Current.
	PendingInvitations int32
	// Sites — действующие площадки (R1.3.5).
	Sites               Usage
	RulesPerDeviceLimit int32
	// MaxRulesOnSingleDevice — наибольшее число правил на одном
	// устройстве (сверяется с RulesPerDeviceLimit).
	MaxRulesOnSingleDevice int32
	// TotalRuleCount — всего правил организации.
	TotalRuleCount       int32
	HistoryRetentionDays int32
	// LimitsOverridden — действует индивидуальное расширение (FR-45).
	LimitsOverridden bool
}

// GetUsageReportResponse — alveola.tenant.v1.GetUsageReportResponse.
type GetUsageReportResponse struct {
	Usage UsageReport
}
