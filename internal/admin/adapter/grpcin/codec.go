package grpcin

import (
	"encoding/json"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "alveola/gen/alveola/admin/v1"
	commonv1 "alveola/gen/alveola/common/v1"
	"alveola/internal/admin/domain"
	"alveola/internal/admin/port"
	"alveola/internal/platform/grpcx"
)

// Сообщения, общие для сервера и клиента (grpcclient): каждое
// преобразование в одну сторону имеет обратное здесь же, и проверка
// «без потерь» сводится к паре функций.

// Типы субъекта: значения port.ActorType, port.ActivityActorType и
// port.KeyDestroyer совпадают с именами alveola.common.v1.ActorType без
// префикса.
const (
	actorOperator = "PLATFORM_OPERATOR"
	actorUser     = "USER"
	actorSystem   = "SYSTEM"
)

// EncActor — субъект в контракте: тип и идентификатор в варианте oneof
// по типу. Неизвестный тип — поле не задано (его отвергает проверка
// модуля, как и пропущенное).
func EncActor(typ, id string) *commonv1.Actor {
	switch typ {
	case actorOperator:
		return &commonv1.Actor{Type: commonv1.ActorType_ACTOR_TYPE_PLATFORM_OPERATOR,
			Id: &commonv1.Actor_SupportOperatorId{SupportOperatorId: id}}
	case actorUser:
		return &commonv1.Actor{Type: commonv1.ActorType_ACTOR_TYPE_USER, Id: &commonv1.Actor_UserId{UserId: id}}
	case actorSystem:
		return &commonv1.Actor{Type: commonv1.ActorType_ACTOR_TYPE_SYSTEM, Id: &commonv1.Actor_SystemJob{SystemJob: id}}
	}
	return nil
}

// DecActor — тип и идентификатор субъекта.
func DecActor(a *commonv1.Actor) (typ, id string) {
	switch a.GetType() {
	case commonv1.ActorType_ACTOR_TYPE_PLATFORM_OPERATOR:
		return actorOperator, a.GetSupportOperatorId()
	case commonv1.ActorType_ACTOR_TYPE_USER:
		return actorUser, a.GetUserId()
	case commonv1.ActorType_ACTOR_TYPE_SYSTEM:
		return actorSystem, a.GetSystemJob()
	case commonv1.ActorType_ACTOR_TYPE_UNSPECIFIED:
	}
	return "", ""
}

func encOperatorActor(a port.Actor) *commonv1.Actor { return EncActor(string(a.Type), a.ID) }

// DecOperatorActor — субъект журнала операторов.
func DecOperatorActor(a *commonv1.Actor) port.Actor {
	typ, id := DecActor(a)
	return port.Actor{Type: port.ActorType(typ), ID: id}
}

// DecState — состояние объекта (JSON) из строки контракта; пусто — нет.
func DecState(s string) json.RawMessage {
	if s == "" {
		return nil
	}
	return json.RawMessage(s)
}

// EncRange — интервал в контракте.
func EncRange(r port.TimeRange) *commonv1.TimeRange { return grpcx.TimeRange(r.From, r.To) }

// DecRange — интервал в типах порта; не RFC 3339 — BadRequest.
func DecRange(r *commonv1.TimeRange) (port.TimeRange, error) {
	from, to, err := grpcx.ParseTimeRange(r)
	return port.TimeRange{From: from, To: to}, err
}

// EncPage — параметры страницы в контракте.
func EncPage(p port.PageRequest) *commonv1.PageRequest {
	return &commonv1.PageRequest{Cursor: p.Cursor, Limit: p.Limit}
}

// DecPage — параметры страницы в типах порта.
func DecPage(p *commonv1.PageRequest) port.PageRequest {
	return port.PageRequest{Cursor: p.GetCursor(), Limit: p.GetLimit()}
}

// EncPageResponse — продолжение перечня в контракте.
func EncPageResponse(p port.PageResponse) *commonv1.PageResponse {
	return &commonv1.PageResponse{NextCursor: p.NextCursor}
}

// DecPageResponse — продолжение перечня в типах порта.
func DecPageResponse(p *commonv1.PageResponse) port.PageResponse {
	return port.PageResponse{NextCursor: p.GetNextCursor()}
}

// EncActivity — запись журнала организации в контракте.
func EncActivity(a port.ActivityLogEntry) *v1.ActivityLogEntry {
	return &v1.ActivityLogEntry{ActivityId: grpcx.IDString(a.ID), TenantId: grpcx.IDString(a.TenantID),
		Actor: EncActor(string(a.ActorType), a.ActorID), Action: ActivityActions.Wire(a.Action),
		TargetType: string(a.TargetType), TargetId: a.TargetID, SiteId: grpcx.IDString(a.SiteID),
		ReasonCode: a.ReasonCode, OccurredAt: grpcx.Timestamp(a.OccurredAt)}
}

// DecActivity — запись журнала организации в типах порта.
func DecActivity(a *v1.ActivityLogEntry) (port.ActivityLogEntry, error) {
	typ, id := DecActor(a.GetActor())
	out := port.ActivityLogEntry{ActorType: port.ActivityActorType(typ), ActorID: id,
		Action: ActivityActions.Port(a.GetAction()), TargetType: port.ActivityTarget(a.GetTargetType()),
		TargetID: a.GetTargetId(), ReasonCode: a.GetReasonCode(), OccurredAt: grpcx.Time(a.GetOccurredAt())}
	err := grpcx.ParseIDs(grpcx.IDField{Value: a.GetActivityId(), Into: &out.ID},
		grpcx.IDField{Value: a.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: a.GetSiteId(), Into: &out.SiteID})
	return out, err
}

// TimestampPtr — необязательный момент: nil — поле не задано.
func TimestampPtr(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

// TimePtr — необязательный момент в типах порта.
func TimePtr(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil {
		return nil
	}
	t := ts.AsTime()
	return &t
}

// actionKeysDestroyed — действие записи уничтожения ключей
// (keyshred.ActionTenantKeysDestroyed): пишет его модуль сам, в
// перечне действий консоли (port.AdminAction) его нет, но журнал
// операторов его возвращает.
const actionKeysDestroyed port.AdminAction = "TENANT_KEYS_DESTROYED"

// Перечисления контракта, общие с клиентом.
var (
	AdminActions = grpcx.NewEnum(map[port.AdminAction]v1.AdminAction{
		port.ActionTenantBlocked:      v1.AdminAction_ADMIN_ACTION_TENANT_BLOCKED,
		port.ActionTenantUnblocked:    v1.AdminAction_ADMIN_ACTION_TENANT_UNBLOCKED,
		port.ActionLimitOverrideSet:   v1.AdminAction_ADMIN_ACTION_LIMIT_OVERRIDE_SET,
		port.ActionDeviceForceRebound: v1.AdminAction_ADMIN_ACTION_DEVICE_FORCE_REBOUND,
		port.ActionClaimCodeReset:     v1.AdminAction_ADMIN_ACTION_CLAIM_CODE_RESET,
		port.ActionCertificateRevoked: v1.AdminAction_ADMIN_ACTION_CERTIFICATE_REVOKED,
		port.ActionClientDataViewed:   v1.AdminAction_ADMIN_ACTION_CLIENT_DATA_VIEWED,
		actionKeysDestroyed:           v1.AdminAction_ADMIN_ACTION_TENANT_KEYS_DESTROYED,
	})
	Phases = grpcx.NewEnum(map[port.ActionPhase]v1.ActionPhase{
		port.PhaseSingle:   v1.ActionPhase_ACTION_PHASE_SINGLE,
		port.PhaseBegin:    v1.ActionPhase_ACTION_PHASE_BEGIN,
		port.PhaseComplete: v1.ActionPhase_ACTION_PHASE_COMPLETE,
	})
	// Outcomes: пустой исход (запись BEGIN) — UNSPECIFIED.
	Outcomes = grpcx.NewEnum(map[port.ActionOutcome]v1.ActionOutcome{
		port.OutcomeSucceeded: v1.ActionOutcome_ACTION_OUTCOME_SUCCEEDED,
		port.OutcomeFailed:    v1.ActionOutcome_ACTION_OUTCOME_FAILED,
	})
	// ActivityActions — все действия контракта, и зарезервированные
	// (PLAN_CHANGED, RETENTION_CLEANUP): их нет в порту, но они есть у
	// модуля (domain.ActivityActions) и могут прийти в отборе.
	ActivityActions = grpcx.NewEnum(map[port.ActivityAction]v1.ActivityAction{
		port.ActivityRoleGranted:              v1.ActivityAction_ACTIVITY_ACTION_ROLE_GRANTED,
		port.ActivityRoleRevoked:              v1.ActivityAction_ACTIVITY_ACTION_ROLE_REVOKED,
		port.ActivitySiteRoleGranted:          v1.ActivityAction_ACTIVITY_ACTION_SITE_ROLE_GRANTED,
		port.ActivitySiteRoleRevoked:          v1.ActivityAction_ACTIVITY_ACTION_SITE_ROLE_REVOKED,
		port.ActivityMemberInvited:            v1.ActivityAction_ACTIVITY_ACTION_MEMBER_INVITED,
		port.ActivityMemberRemoved:            v1.ActivityAction_ACTIVITY_ACTION_MEMBER_REMOVED,
		port.ActivityDeviceBound:              v1.ActivityAction_ACTIVITY_ACTION_DEVICE_BOUND,
		port.ActivityDeviceUnbound:            v1.ActivityAction_ACTIVITY_ACTION_DEVICE_UNBOUND,
		port.ActivityDeviceSiteChanged:        v1.ActivityAction_ACTIVITY_ACTION_DEVICE_SITE_CHANGED,
		port.ActivityRuleCreated:              v1.ActivityAction_ACTIVITY_ACTION_RULE_CREATED,
		port.ActivityRuleUpdated:              v1.ActivityAction_ACTIVITY_ACTION_RULE_UPDATED,
		port.ActivityRuleDeleted:              v1.ActivityAction_ACTIVITY_ACTION_RULE_DELETED,
		port.ActivityAlertAcknowledged:        v1.ActivityAction_ACTIVITY_ACTION_ALERT_ACKNOWLEDGED,
		port.ActivityAlertResolved:            v1.ActivityAction_ACTIVITY_ACTION_ALERT_RESOLVED,
		domain.ActivityPlanChanged:            v1.ActivityAction_ACTIVITY_ACTION_PLAN_CHANGED,
		port.ActivityDataExportRequested:      v1.ActivityAction_ACTIVITY_ACTION_DATA_EXPORT_REQUESTED,
		port.ActivityDataDeletionRequested:    v1.ActivityAction_ACTIVITY_ACTION_DATA_DELETION_REQUESTED,
		domain.ActivityRetentionCleanup:       v1.ActivityAction_ACTIVITY_ACTION_RETENTION_CLEANUP,
		port.ActivityDeviceCertificateRevoked: v1.ActivityAction_ACTIVITY_ACTION_DEVICE_CERTIFICATE_REVOKED,
	})
	States = grpcx.NewEnum(map[port.PlatformState]v1.PlatformState{
		port.StateOperational: v1.PlatformState_PLATFORM_STATE_OPERATIONAL,
		port.StateDegraded:    v1.PlatformState_PLATFORM_STATE_DEGRADED,
		port.StateMajorOutage: v1.PlatformState_PLATFORM_STATE_MAJOR_OUTAGE,
		port.StateMaintenance: v1.PlatformState_PLATFORM_STATE_MAINTENANCE,
	})
)
