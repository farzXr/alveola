package port

import (
	"context"

	"github.com/google/uuid"

	"alveola/internal/admin/domain"
)

// ActivityLog — журнал действий внутри организации (FR-35a, US-705):
// методы RecordActivity и QueryActivityLog
// alveola.admin.v1.PlatformAdminService. Отдельный интерфейс того же
// сервиса, как KeyDestruction и PlatformHealth: журналу организации не
// нужны перехватчики оператора платформы (admin.proto, QueryActivityLog).
//
// Модули-источники журнал НЕ вызывают: они публикуют событие
// activity.recorded в свою исходящую таблицу в транзакции изменения
// (PublishActivity), а RecordActivity вызывает потребитель события
// модуля admin (admin.proto, RecordActivity: межсхемная запись запрещена).
type ActivityLog interface {
	// RecordActivity — запись действия по событию EventID. Повтор
	// события — Duplicate без второй записи. Организации нет (данные
	// удалены) — запись отбрасывается без ошибки: журнал удалённой
	// организации не восстанавливается поздней доставкой. Нарушение
	// правил записи — apperr.Invalid.
	RecordActivity(ctx context.Context, req RecordActivityRequest) (RecordActivityResponse, error)
	// QueryActivityLog — журнал организации, новые записи первыми.
	// Тариф не проверяется: просмотр в интерфейсе ограничивает Gateway
	// (Pro и Enterprise, FR-35a), а выгрузка данных (FR-46) включает
	// журнал при любом тарифе. Неверный курсор — apperr.BadRequest.
	QueryActivityLog(ctx context.Context, req QueryActivityLogRequest) (QueryActivityLogResponse, error)
}

// ActivityAction — alveola.admin.v1.ActivityAction без префикса.
type ActivityAction = domain.ActivityAction

// Действия журнала организации.
const (
	ActivityRoleGranted              = domain.ActivityRoleGranted
	ActivityRoleRevoked              = domain.ActivityRoleRevoked
	ActivitySiteRoleGranted          = domain.ActivitySiteRoleGranted
	ActivitySiteRoleRevoked          = domain.ActivitySiteRoleRevoked
	ActivityMemberInvited            = domain.ActivityMemberInvited
	ActivityMemberRemoved            = domain.ActivityMemberRemoved
	ActivityDeviceBound              = domain.ActivityDeviceBound
	ActivityDeviceUnbound            = domain.ActivityDeviceUnbound
	ActivityDeviceSiteChanged        = domain.ActivityDeviceSiteChanged
	ActivityRuleCreated              = domain.ActivityRuleCreated
	ActivityRuleUpdated              = domain.ActivityRuleUpdated
	ActivityRuleDeleted              = domain.ActivityRuleDeleted
	ActivityAlertAcknowledged        = domain.ActivityAlertAcknowledged
	ActivityAlertResolved            = domain.ActivityAlertResolved
	ActivityDataExportRequested      = domain.ActivityDataExportRequested
	ActivityDataDeletionRequested    = domain.ActivityDataDeletionRequested
	ActivityDeviceCertificateRevoked = domain.ActivityDeviceCertificateRevoked
)

// ParseWireActivity — действие по записи REST-контракта
// ("site_role.granted"); обратное — ActivityAction.Wire. Неизвестная
// запись — ошибка.
func ParseWireActivity(s string) (ActivityAction, error) { return domain.ParseWireActivity(s) }

// ActivityTarget — тип объекта действия (перечень targetType контракта).
type ActivityTarget = domain.ActivityTarget

// Типы объекта.
const (
	TargetSite        = domain.TargetSite
	TargetDevice      = domain.TargetDevice
	TargetRule        = domain.TargetRule
	TargetAlert       = domain.TargetAlert
	TargetMember      = domain.TargetMember
	TargetInvitation  = domain.TargetInvitation
	TargetDataRequest = domain.TargetDataRequest
)

// ActivityActorType — субъект записи журнала организации: пользователь
// либо автоматика (сотрудник платформы в журнал организации не входит,
// US-705).
type ActivityActorType = domain.ActivityActorType

// Субъекты журнала организации.
const (
	ActivityActorUser   = domain.ActivityActorUser
	ActivityActorSystem = domain.ActivityActorSystem
)

// ActivityLogEntry — alveola.admin.v1.ActivityLogEntry.
type ActivityLogEntry = domain.Activity

// RecordActivityRequest — alveola.admin.v1.RecordActivityRequest. Entry.ID
// не задаётся: идентификатор записи — EventID.
type RecordActivityRequest struct {
	EventID uuid.UUID
	Entry   ActivityLogEntry
}

// RecordActivityResponse — alveola.admin.v1.RecordActivityResponse.
type RecordActivityResponse struct {
	Duplicate bool
}

// QueryActivityLogRequest — alveola.admin.v1.QueryActivityLogRequest.
// Поле site_filter не перенесено: журнал читает только владелец
// организации (SA/10), его область — вся организация.
type QueryActivityLogRequest struct {
	TenantID uuid.UUID
	// Actions — отбор по действиям; пусто — все.
	Actions []ActivityAction
	// ActorUserID — отбор по пользователю-субъекту; uuid.Nil — все.
	ActorUserID uuid.UUID
	Range       TimeRange
	Page        PageRequest
}

// QueryActivityLogResponse — alveola.admin.v1.QueryActivityLogResponse.
type QueryActivityLogResponse struct {
	Entries []ActivityLogEntry
	Page    PageResponse
}
