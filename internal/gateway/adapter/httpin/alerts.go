package httpin

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"alveola/api"
	"alveola/internal/gateway/app/tenantctx"
	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// Тревоги и права (authorization-model.md, раздел 1.1): тревога — не
// сущность схемы отношений; право проверяется на её устройстве
// (device.view — просмотр, device.acknowledge — подтверждение и ручное
// закрытие). Тревога
// читается в организации (RLS), затем проверяется право: тревога чужой
// организации и тревога устройства вне области действия неотличимы от
// несуществующей (404). Следствие правила «доступ следует за
// устройством» (там же): тревогу устройства, отвязанного от организации,
// карточкой не открыть — она остаётся в журнале (listAlerts).

// errBadState — значение фильтра state вне перечня контракта.
var errBadState = errors.New("httpin: неизвестное состояние тревоги")

// GetAlert — GET /organizations/{orgId}/alerts/{alertId}: карточка тревоги
// (x-required-permission device.view на устройстве тревоги). alert_id —
// тот, что присвоил Monitoring & Rules (FR-22c).
func (s *Server) GetAlert(ctx context.Context, req api.GetAlertRequestObject) (api.GetAlertResponseObject, error) {
	_, a, err := s.authorizeAlert(ctx, req.AlertId, authz.PermView)
	if err != nil {
		return nil, err
	}
	return api.GetAlert200JSONResponse(alert(a)), nil
}

// AcknowledgeAlert — POST /organizations/{orgId}/alerts/{alertId}/ack:
// подтверждение тревоги (FR-29; US-602; x-required-permission
// device.acknowledge на устройстве тревоги — Owner, Admin и Operator).
// Тревога переходит в acknowledged, запланированные напоминания
// отменяются, событие смены состояния уходит в Notifications. Повторное
// подтверждение — 200 с той же тревогой; закрытая — 409.
func (s *Server) AcknowledgeAlert(ctx context.Context, req api.AcknowledgeAlertRequestObject) (api.AcknowledgeAlertResponseObject, error) {
	tc, a, err := s.authorizeAlert(ctx, req.AlertId, authz.PermAcknowledge)
	if err != nil {
		return nil, err
	}
	resp, err := s.rules.AcknowledgeAlert(ctx, monitoringport.AcknowledgeAlertRequest{
		AlertID: a.ID, TenantID: tc.TenantID, AcknowledgedByUserID: tc.UserID,
	})
	if err != nil {
		return nil, err
	}
	return api.AcknowledgeAlert200JSONResponse(alert(resp.Alert)), nil
}

// ResolveAlert — POST /organizations/{orgId}/alerts/{alertId}/resolve:
// ручное закрытие тревоги с обязательным комментарием (FR-22d; US-506;
// x-required-permission device.acknowledge на устройстве тревоги — Owner,
// Admin и Operator; на площадке — Admin и Operator площадки). Тревога
// переходит в resolved с основанием manual, состояние оценки правила
// сбрасывается, напоминания отменяются. Закрытая — 409; комментарий вне
// 3–500 символов (в том числе пустой) — 422; запрос без тела — 400.
func (s *Server) ResolveAlert(ctx context.Context, req api.ResolveAlertRequestObject) (api.ResolveAlertResponseObject, error) {
	tc, a, err := s.authorizeAlert(ctx, req.AlertId, authz.PermAcknowledge)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	resp, err := s.rules.ResolveAlert(ctx, monitoringport.ResolveAlertRequest{
		AlertID: a.ID, TenantID: tc.TenantID, ResolvedByUserID: tc.UserID, Comment: req.Body.Comment,
	})
	if err != nil {
		return nil, err
	}
	return api.ResolveAlert200JSONResponse(alert(resp.Alert)), nil
}

// ListAlerts — GET /organizations/{orgId}/alerts: журнал тревог
// организации, новые первыми (FR-31; x-required-permission
// organization.view). Фильтры — состояния, устройство, интервал
// срабатывания [from, to), площадки. Фильтр устройства, не являющийся
// идентификатором, и пустой интервал (from ≥ to) — пустой журнал: оба —
// допустимые схемой значения, ответ 422 контракт у операции не описывает.
// Носителю роли площадки — только тревоги доступных ему площадок по
// площадке тревоги (FR-57; R1.3.7): отбор сужается на сервере, а
// нераспределённые не попадают.
func (s *Server) ListAlerts(ctx context.Context, req api.ListAlertsRequestObject) (api.ListAlertsResponseObject, error) {
	tc, sc, err := s.scoped(ctx)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	empty := api.ListAlerts200JSONResponse(api.AlertList{Items: []api.Alert{}})
	in := monitoringport.ListAlertsRequest{TenantID: tc.TenantID,
		Page: monitoringport.PageRequest{Cursor: p.Cursor, Limit: p.Limit}}
	if req.Params.State != nil {
		for _, st := range *req.Params.State {
			if !st.Valid() {
				return nil, apperr.Wrap(apperr.BadRequest, errBadState)
			}
			in.States = append(in.States, monitoringport.AlertState(strings.ToUpper(string(st))))
		}
	}
	if req.Params.DeviceId != nil && *req.Params.DeviceId != "" {
		id, ok := filterID(*req.Params.DeviceId)
		if !ok {
			return empty, nil
		}
		in.DeviceID = id
	}
	if req.Params.From != nil {
		in.Range.From = *req.Params.From
	}
	if req.Params.To != nil {
		in.Range.To = *req.Params.To
	}
	if !in.Range.From.IsZero() && !in.Range.To.IsZero() && !in.Range.From.Before(in.Range.To) {
		return empty, nil
	}
	var requested []uuid.UUID
	if req.Params.SiteIds != nil {
		requested = *req.Params.SiteIds
	}
	var ok bool
	in.SiteFilter.SiteIDs, in.SiteFilter.IncludeUnassigned, ok = siteFilter(sc, requested,
		req.Params.IncludeUnassigned != nil && *req.Params.IncludeUnassigned)
	if !ok {
		return empty, nil
	}
	resp, err := s.rules.ListAlerts(ctx, in)
	if err != nil {
		return nil, err
	}
	out := api.AlertList{Items: make([]api.Alert, 0, len(resp.Alerts)), NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, a := range resp.Alerts {
		out.Items = append(out.Items, alert(a))
	}
	return api.ListAlerts200JSONResponse(out), nil
}

// authorizeAlert — контекст организации, тревога пути и право p на её
// устройство. Неразбираемый идентификатор, тревога чужой организации и
// тревога устройства вне области действия — один ответ 404.
func (s *Server) authorizeAlert(ctx context.Context, raw string, p authz.Permission) (tenantctx.Context,
	monitoringport.Alert, error) {
	tc, err := tenantctx.Require(ctx)
	if err != nil {
		return tenantctx.Context{}, monitoringport.Alert{}, err
	}
	id, err := parseID(raw)
	if err != nil {
		return tenantctx.Context{}, monitoringport.Alert{}, err
	}
	resp, err := s.rules.GetAlert(ctx, monitoringport.GetAlertRequest{AlertID: id, TenantID: tc.TenantID})
	if err != nil {
		return tenantctx.Context{}, monitoringport.Alert{}, err
	}
	if err := authz.Require(ctx, s.authz, authz.Subject{TenantID: tc.TenantID, UserID: tc.UserID}, p,
		authz.Device(resp.Alert.DeviceID)); err != nil {
		return tenantctx.Context{}, monitoringport.Alert{}, err
	}
	return tc, resp.Alert, nil
}

// alert — тревога в типах контракта. Метрика, значение и порог — снимки
// срабатывания; у тревоги о потере связи их нет (null), как и правила.
func alert(a monitoringport.Alert) api.Alert {
	out := api.Alert{
		Id: a.ID, DeviceId: a.DeviceID, Kind: alertKind[a.Kind], State: alertState[a.State],
		Severity: api.AlertSeverity(ruleSeverity[a.Severity]), TriggeredAt: a.TriggeredAt,
		RepeatIndex: int(a.RepeatIndex),
	}
	if a.SiteID != uuid.Nil {
		site := a.SiteID
		out.SiteId = &site
	}
	if a.RuleID != uuid.Nil {
		rule := a.RuleID.String()
		out.RuleId = &rule
		metric := api.AlertMetric(ruleMetric[a.Metric])
		value, threshold := a.Value, a.Threshold
		out.Metric, out.Value, out.Threshold = &metric, &value, &threshold
	}
	if !a.AcknowledgedAt.IsZero() {
		at, by := a.AcknowledgedAt, a.AcknowledgedBy
		out.AcknowledgedAt, out.AcknowledgedByUserId = &at, &by
	}
	if !a.ResolvedAt.IsZero() {
		at := a.ResolvedAt
		res := alertResolution[a.Resolution]
		out.ResolvedAt, out.Resolution = &at, &res
	}
	if a.ResolvedBy != uuid.Nil {
		by, comment := a.ResolvedBy, a.ResolutionComment
		out.ResolvedByUserId, out.ResolutionComment = &by, &comment
	}
	if r, ok := alertOfflineReason[a.OfflineReason]; ok {
		out.OfflineReason = &r
	}
	return out
}

// Значения перечислений тревоги в контракте REST.
var (
	alertKind = map[monitoringport.AlertKind]api.AlertKind{
		monitoringport.KindThresholdBreach: api.AlertKindThresholdBreach,
		monitoringport.KindDeviceOffline:   api.AlertKindDeviceOffline,
	}
	alertOfflineReason = map[monitoringport.OfflineReason]api.AlertOfflineReason{
		monitoringport.OfflineHeartbeatTimeout: api.AlertOfflineReasonHeartbeatTimeout,
		monitoringport.OfflineNotReturned:      api.AlertOfflineReasonNotReturnedAfterMaintenance,
	}
	alertState = map[monitoringport.AlertState]api.AlertState{
		monitoringport.AlertStateFiring:       api.AlertStateFiring,
		monitoringport.AlertStateAcknowledged: api.AlertStateAcknowledged,
		monitoringport.AlertStateResolved:     api.AlertStateResolved,
	}
	alertResolution = map[monitoringport.AlertResolution]api.AlertResolution{
		monitoringport.ResolutionRecoveryConfirmed: api.AlertResolutionRecoveryConfirmed,
		monitoringport.ResolutionManual:            api.AlertResolutionManual,
		monitoringport.ResolutionDeviceOnline:      api.AlertResolutionDeviceOnline,
		monitoringport.ResolutionDeviceUnbound:     api.AlertResolutionDeviceUnbound,
		monitoringport.ResolutionRuleDeleted:       api.AlertResolutionRuleDeleted,
	}
)
