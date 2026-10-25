package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ActivityAction — действие в журнале действий организации (FR-35a);
// значения — alveola.admin.v1.ActivityAction без префикса.
type ActivityAction string

// Действия журнала организации.
const (
	ActivityRoleGranted              ActivityAction = "ROLE_GRANTED"
	ActivityRoleRevoked              ActivityAction = "ROLE_REVOKED"
	ActivitySiteRoleGranted          ActivityAction = "SITE_ROLE_GRANTED"
	ActivitySiteRoleRevoked          ActivityAction = "SITE_ROLE_REVOKED"
	ActivityMemberInvited            ActivityAction = "MEMBER_INVITED"
	ActivityMemberRemoved            ActivityAction = "MEMBER_REMOVED"
	ActivityDeviceBound              ActivityAction = "DEVICE_BOUND"
	ActivityDeviceUnbound            ActivityAction = "DEVICE_UNBOUND"
	ActivityDeviceSiteChanged        ActivityAction = "DEVICE_SITE_CHANGED"
	ActivityRuleCreated              ActivityAction = "RULE_CREATED"
	ActivityRuleUpdated              ActivityAction = "RULE_UPDATED"
	ActivityRuleDeleted              ActivityAction = "RULE_DELETED"
	ActivityAlertAcknowledged        ActivityAction = "ALERT_ACKNOWLEDGED"
	ActivityAlertResolved            ActivityAction = "ALERT_RESOLVED"
	ActivityPlanChanged              ActivityAction = "PLAN_CHANGED"
	ActivityDataExportRequested      ActivityAction = "DATA_EXPORT_REQUESTED"
	ActivityDataDeletionRequested    ActivityAction = "DATA_DELETION_REQUESTED"
	ActivityRetentionCleanup         ActivityAction = "RETENTION_CLEANUP"
	ActivityDeviceCertificateRevoked ActivityAction = "DEVICE_CERTIFICATE_REVOKED"
)

// ActivityActions — все действия в порядке перечисления контракта.
var ActivityActions = []ActivityAction{
	ActivityRoleGranted, ActivityRoleRevoked, ActivitySiteRoleGranted, ActivitySiteRoleRevoked,
	ActivityMemberInvited, ActivityMemberRemoved, ActivityDeviceBound, ActivityDeviceUnbound,
	ActivityDeviceSiteChanged, ActivityRuleCreated, ActivityRuleUpdated, ActivityRuleDeleted,
	ActivityAlertAcknowledged, ActivityAlertResolved, ActivityPlanChanged, ActivityDataExportRequested,
	ActivityDataDeletionRequested, ActivityRetentionCleanup, ActivityDeviceCertificateRevoked,
}

// ErrUnknownActivity — действие не из перечня ActivityAction.
var ErrUnknownActivity = errors.New("admin: неизвестное действие журнала организации")

// ParseActivityAction проверяет, что действие — из перечня.
func ParseActivityAction(s string) (ActivityAction, error) {
	for _, a := range ActivityActions {
		if string(a) == s {
			return a, nil
		}
	}
	return "", fmt.Errorf("%w: %q", ErrUnknownActivity, s)
}

// Wire — запись действия в REST-контракте (ActivityLogEntry.action):
// часть до последнего подчёркивания — объект, после — событие, в нижнем
// регистре через точку: SITE_ROLE_GRANTED — "site_role.granted".
func (a ActivityAction) Wire() string {
	s := strings.ToLower(string(a))
	i := strings.LastIndex(s, "_")
	if i < 0 {
		return s
	}
	return s[:i] + "." + s[i+1:]
}

// ParseWireActivity — действие по записи контракта; неизвестная запись —
// ErrUnknownActivity.
func ParseWireActivity(s string) (ActivityAction, error) {
	for _, a := range ActivityActions {
		if a.Wire() == s {
			return a, nil
		}
	}
	return "", fmt.Errorf("%w: %q", ErrUnknownActivity, s)
}

// ActivityTarget — тип объекта действия; значения — перечень targetType
// схемы ActivityLogEntry контракта.
type ActivityTarget string

// Типы объекта.
const (
	TargetSite         ActivityTarget = "site"
	TargetDevice       ActivityTarget = "device"
	TargetRule         ActivityTarget = "rule"
	TargetAlert        ActivityTarget = "alert"
	TargetMember       ActivityTarget = "member"
	TargetInvitation   ActivityTarget = "invitation"
	TargetDataRequest  ActivityTarget = "data_request"
	TargetSubscription ActivityTarget = "subscription"
	TargetChannel      ActivityTarget = "channel"
)

var activityTargets = []ActivityTarget{
	TargetSite, TargetDevice, TargetRule, TargetAlert, TargetMember, TargetInvitation, TargetDataRequest,
	TargetSubscription, TargetChannel,
}

// ActivityActorType — субъект записи журнала организации:
// alveola.common.v1.ActorType без PLATFORM_OPERATOR. Действия
// сотрудников платформы в журнал организации не входят (US-705): их
// фиксирует журнал операторов.
type ActivityActorType string

// Субъекты журнала организации.
const (
	ActivityActorUser   ActivityActorType = "USER"
	ActivityActorSystem ActivityActorType = "SYSTEM"
)

// Activity — запись журнала действий организации (admin.proto,
// ActivityLogEntry).
type Activity struct {
	// ID — event_id события activity.recorded: ключ идемпотентности.
	ID       uuid.UUID
	TenantID uuid.UUID
	// ActorType и ActorID — субъект: пользователь (ActorID —
	// идентификатор пользователя) либо автоматика (ActorID — имя
	// процесса, Actor.system_job).
	ActorType  ActivityActorType
	ActorID    string
	Action     ActivityAction
	TargetType ActivityTarget
	// TargetID — идентификатор объекта; пусто — объект без
	// идентификатора.
	TargetID string
	// SiteID — площадка объекта; uuid.Nil — вне площадок.
	SiteID uuid.UUID
	// ReasonCode — код основания из закрытого перечня источника.
	ReasonCode string
	OccurredAt time.Time
}

// ErrInvalidActivity — запись журнала организации нарушает правила.
var ErrInvalidActivity = errors.New("admin: недопустимая запись журнала организации")

// maxActivityField — предел длины текстовых полей записи: идентификаторы
// и коды, а не произвольный текст.
const maxActivityField = 100

// Validate проверяет запись: организация и момент заданы; субъект —
// пользователь с идентификатором-UUID либо автоматика с именем
// процесса; действие и тип объекта — из перечней; текстовые поля — не
// длиннее предела.
func (a Activity) Validate() error {
	switch {
	case a.ID == uuid.Nil:
		return fmt.Errorf("%w: нет идентификатора события", ErrInvalidActivity)
	case a.TenantID == uuid.Nil:
		return fmt.Errorf("%w: нет организации", ErrInvalidActivity)
	case a.OccurredAt.IsZero():
		return fmt.Errorf("%w: нет момента действия", ErrInvalidActivity)
	}
	switch a.ActorType {
	case ActivityActorUser:
		if _, err := uuid.Parse(a.ActorID); err != nil {
			return fmt.Errorf("%w: субъект-пользователь без идентификатора", ErrInvalidActivity)
		}
	case ActivityActorSystem:
		if a.ActorID == "" {
			return fmt.Errorf("%w: автоматика без имени процесса", ErrInvalidActivity)
		}
	default:
		return fmt.Errorf("%w: субъект %q не входит в журнал организации", ErrInvalidActivity, a.ActorType)
	}
	if _, err := ParseActivityAction(string(a.Action)); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidActivity, err)
	}
	known := false
	for _, t := range activityTargets {
		known = known || t == a.TargetType
	}
	if !known {
		return fmt.Errorf("%w: тип объекта %q", ErrInvalidActivity, a.TargetType)
	}
	for _, f := range []string{a.ActorID, a.TargetID, a.ReasonCode} {
		if len(f) > maxActivityField {
			return fmt.Errorf("%w: поле длиннее %d символов", ErrInvalidActivity, maxActivityField)
		}
	}
	return nil
}
