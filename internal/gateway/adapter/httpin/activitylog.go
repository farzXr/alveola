package httpin

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"alveola/api"
	adminport "alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// Журнал действий внутри организации (FR-35a, US-705; R2.7.1). Право —
// organization.manage_billing: журнал видит только Owner
// (SA/10-role-policy.md, строка «Просмотр журнала действий организации»;
// сверка R0.10.6, G1-68). Тариф — Pro и Enterprise (14-pricing-model.md,
// раздел 2) — проверяет Gateway, а не модуль admin: порт журнала читает и
// выгрузка данных организации, которой журнал отдаётся при любом тарифе.

var (
	errNoActivityLog = errors.New("httpin: журнал действий организации не подключён")
	errActivityPlan  = errors.New("httpin: журнал действий недоступен на тарифе организации")
	errActivityKind  = errors.New("httpin: неизвестный вид действия")
)

// activityPlans — тарифы, на которых журнал доступен для просмотра.
var activityPlans = map[tenantport.Plan]bool{tenantport.PlanPro: true, tenantport.PlanEnterprise: true}

// ListActivityLog — GET /organizations/{orgId}/audit-log: журнал
// организации, новые записи первыми, с отбором по пользователю, виду
// действия и интервалу [from, to). Имя участника-субъекта — из перечня
// активных участников; исключённого в перечне нет, его имя затёрто
// (10e/08, anonymizationRule) — actorDisplayName null.
func (s *Server) ListActivityLog(ctx context.Context, req api.ListActivityLogRequestObject) (api.ListActivityLogResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermManageBilling)
	if err != nil {
		return nil, err
	}
	if !activityPlans[tc.Plan] {
		return nil, apperr.Explained(apperr.PlanFeatureUnavailable, errActivityPlan,
			"Журнал действий в организации доступен на тарифах Pro и Enterprise.")
	}
	if s.activity == nil {
		return nil, apperr.Wrap(apperr.Unavailable, errNoActivityLog)
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	in := adminport.QueryActivityLogRequest{TenantID: tc.TenantID,
		Page: adminport.PageRequest{Cursor: p.Cursor, Limit: p.Limit}}
	if req.Params.ActorUserId != nil {
		in.ActorUserID = *req.Params.ActorUserId
	}
	if req.Params.Action != nil {
		action, err := adminport.ParseWireActivity(string(*req.Params.Action))
		if err != nil {
			return nil, apperr.Wrap(apperr.BadRequest, errors.Join(errActivityKind, err))
		}
		in.Actions = []adminport.ActivityAction{action}
	}
	if req.Params.From != nil {
		in.Range.From = *req.Params.From
	}
	if req.Params.To != nil {
		in.Range.To = *req.Params.To
	}
	resp, err := s.activity.QueryActivityLog(ctx, in)
	if err != nil {
		return nil, err
	}
	names, err := s.memberNames(ctx, tc.TenantID, resp.Entries)
	if err != nil {
		return nil, err
	}
	out := api.ActivityLogPage{Items: make([]api.ActivityLogEntry, 0, len(resp.Entries)),
		NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, e := range resp.Entries {
		out.Items = append(out.Items, activityEntry(e, names))
	}
	return api.ListActivityLog200JSONResponse(out), nil
}

// memberNames — имена активных участников организации по идентификатору
// пользователя; перечень читается, только если на странице есть
// действия пользователей.
func (s *Server) memberNames(ctx context.Context, tenantID uuid.UUID, entries []adminport.ActivityLogEntry) (map[string]string, error) {
	names := map[string]string{}
	users := false
	for _, e := range entries {
		users = users || e.ActorType == adminport.ActivityActorUser
	}
	if !users {
		return names, nil
	}
	cursor := ""
	for {
		r, err := s.tenants.ListMembers(ctx, tenantport.ListMembersRequest{TenantID: tenantID, Cursor: cursor, Limit: 200})
		if err != nil {
			return nil, err
		}
		for _, m := range r.Members {
			names[m.UserID.String()] = m.DisplayName
		}
		// Курсор, который не продвигается, — конец перечня: защита от
		// бесконечного цикла при дефекте порта.
		if r.NextCursor == "" || r.NextCursor == cursor {
			return names, nil
		}
		cursor = r.NextCursor
	}
}

// activityEntry — запись журнала в типах контракта.
func activityEntry(e adminport.ActivityLogEntry, names map[string]string) api.ActivityLogEntry {
	actorID := e.ActorID
	out := api.ActivityLogEntry{
		Id: e.ID, ActorType: api.ActivityLogEntryActorTypeSystem, ActorId: &actorID,
		Action: api.ActivityAction(e.Action.Wire()), TargetType: api.ActivityLogEntryTargetType(e.TargetType),
		OccurredAt: e.OccurredAt,
	}
	if e.ActorType == adminport.ActivityActorUser {
		out.ActorType = api.ActivityLogEntryActorTypeUser
		if name, ok := names[e.ActorID]; ok && name != "" {
			out.ActorDisplayName = &name
		}
	}
	if e.TargetID != "" {
		id := e.TargetID
		out.TargetId = &id
	}
	if e.SiteID != uuid.Nil {
		id := e.SiteID
		out.SiteId = &id
	}
	if e.ReasonCode != "" {
		r := e.ReasonCode
		out.ReasonCode = &r
	}
	return out
}
