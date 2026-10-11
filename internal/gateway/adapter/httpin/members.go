package httpin

import (
	"context"
	"strings"

	"alveola/api"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// ListMembers — GET /organizations/{orgId}/members: активные участники
// организации (FR-49; x-required-permission organization.view).
func (s *Server) ListMembers(ctx context.Context, req api.ListMembersRequestObject) (api.ListMembersResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermView)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	resp, err := s.tenants.ListMembers(ctx, tenantport.ListMembersRequest{TenantID: tc.TenantID, Cursor: p.Cursor, Limit: p.Limit})
	if err != nil {
		return nil, err
	}
	out := api.MemberList{Items: make([]api.Member, 0, len(resp.Members)), NextCursor: nextCursor(resp.NextCursor)}
	for _, m := range resp.Members {
		out.Items = append(out.Items, member(m))
	}
	return api.ListMembers200JSONResponse(out), nil
}

// UpdateMemberRole — PATCH /organizations/{orgId}/members/{userId}: смена
// роли участника (FR-8, FR-49; US-211; x-required-permission
// organization.administer — решение Р-5). none — снять роль уровня
// организации: область действия — площадки с ролями (R1.3.6). Роль
// OWNER назначает и отзывает только владелец (403 модуля tenant). Новая роль действует со
// следующего запроса участника: решения о доступе читают её из
// tenants.users на каждый запрос; сессии участника завершает Gateway по
// событию tenant.member.changed (internal/gateway/adapter/bus).
func (s *Server) UpdateMemberRole(ctx context.Context, req api.UpdateMemberRoleRequestObject) (api.UpdateMemberRoleResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	user, err := parseID(req.UserId)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	role, ok := parseRoleAssignment(req.Body.Role)
	if !ok {
		return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/role", Detail: "неизвестная роль", Code: "invalid-enum"})
	}
	resp, err := s.tenants.AssignRole(ctx, tenantport.AssignRoleRequest{
		TenantID: tc.TenantID, UserID: user, Role: role, ChangedByUserID: tc.UserID,
	})
	if err != nil {
		return nil, err
	}
	return api.UpdateMemberRole200JSONResponse(member(resp.Membership)), nil
}

// RemoveMember — DELETE /organizations/{orgId}/members/{userId}:
// исключение участника (FR-49; US-211; x-required-permission
// organization.administer). Учётную запись отключает Identity & Access,
// сессии завершает Gateway — по событию tenant.member.changed (REMOVED).
// Чужой и несуществующий участник — 404 с одним телом.
func (s *Server) RemoveMember(ctx context.Context, req api.RemoveMemberRequestObject) (api.RemoveMemberResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	user, err := parseID(req.UserId)
	if err != nil {
		return nil, err
	}
	if _, err := s.tenants.RemoveMember(ctx, tenantport.RemoveMemberRequest{
		TenantID: tc.TenantID, UserID: user, RemovedByUserID: tc.UserID,
	}); err != nil {
		return nil, err
	}
	return api.RemoveMember204Response{}, nil
}

// displayName — отображаемое имя участника в контракте: пустое — поле
// отсутствует.
func displayName(name string) *string {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	return &name
}

// parseRoleAssignment — назначаемая роль контракта (MemberRoleAssignment):
// роль организации либо none — пустая роль порта (роли уровня
// организации нет).
func parseRoleAssignment(r api.MemberRoleAssignment) (tenantport.OrgRole, bool) {
	if r == api.MemberRoleAssignmentNone {
		return "", true
	}
	return parseRole(api.Role(r))
}
