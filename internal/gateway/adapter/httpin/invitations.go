package httpin

import (
	"context"
	"errors"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"alveola/api"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// CreateInvitation — POST /organizations/{orgId}/invitations: приглашение
// участника с ролью (FR-7, FR-8; US-201; x-required-permission
// organization.administer — Owner и Admin, решение Р-5). Роль не указана
// — viewer. Письмо со ссылкой отправляет служба доставки по событию
// модуля tenant; токен в ответ не попадает.
func (s *Server) CreateInvitation(ctx context.Context, req api.CreateInvitationRequestObject) (api.CreateInvitationResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	var role tenantport.OrgRole
	if req.Body.Role != nil {
		r, ok := parseRole(*req.Body.Role)
		if !ok {
			return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/role", Detail: "неизвестная роль", Code: "invalid-enum"})
		}
		role = r
	}
	resp, err := s.tenants.InviteUser(ctx, tenantport.InviteUserRequest{
		TenantID: tc.TenantID, Email: string(req.Body.Email), Role: role, InvitedByUserID: tc.UserID,
	})
	if err != nil {
		return nil, err
	}
	location := BaseURL + "/organizations/" + tc.TenantID.String() + "/invitations/" + resp.Invitation.InvitationID.String()
	return api.CreateInvitation201JSONResponse{
		Body:    invitation(resp.Invitation),
		Headers: api.CreateInvitation201ResponseHeaders{Location: &location},
	}, nil
}

// ListInvitations — GET /organizations/{orgId}/invitations: «список
// активных приглашений» — действующие и непросроченные
// (x-required-permission organization.administer).
func (s *Server) ListInvitations(ctx context.Context, req api.ListInvitationsRequestObject) (api.ListInvitationsResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	resp, err := s.tenants.ListInvitations(ctx, tenantport.ListInvitationsRequest{
		TenantID: tc.TenantID, Statuses: []tenantport.InvitationStatus{tenantport.InvitationPending}, Page: p,
	})
	if err != nil {
		return nil, err
	}
	out := api.InvitationList{Items: make([]api.Invitation, 0, len(resp.Invitations)), NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, inv := range resp.Invitations {
		out.Items = append(out.Items, invitation(inv))
	}
	return api.ListInvitations200JSONResponse(out), nil
}

// RevokeInvitation — DELETE /organizations/{orgId}/invitations/{invitationId}
// (x-required-permission organization.administer). Чужое,
// несуществующее, принятое и уже отозванное приглашение — 404 с одним
// телом.
func (s *Server) RevokeInvitation(ctx context.Context, req api.RevokeInvitationRequestObject) (api.RevokeInvitationResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	id, err := parseID(req.InvitationId)
	if err != nil {
		return nil, err
	}
	if _, err := s.tenants.RevokeInvitation(ctx, tenantport.RevokeInvitationRequest{
		InvitationID: id, TenantID: tc.TenantID, RevokedByUserID: tc.UserID,
	}); err != nil {
		return nil, err
	}
	return api.RevokeInvitation204Response{}, nil
}

var errHasOrganizationAccept = errors.New("httpin: пользователь уже состоит в организации — приглашение не принимается")

// AcceptInvitation — POST /invitations/{token}/accept: приглашённый
// принимает приглашение (FR-7; US-201; x-required-permission self).
// Требует аутентифицированного пользователя без организации: учётная
// запись создаётся им самим на странице Keycloak (вход и регистрация —
// как у владельца, US-101), и утверждения tenant_id у неё нет.
// Пользователь, уже состоящий в организации, — 409 (контракт): токен
// несёт одну организацию.
//
// После принятия Identity & Access по событию tenant.member.changed
// привязывает учётную запись к организации (атрибут tenant_id), и
// организация появляется в сессии при следующем обновлении токена —
// GET /me обновляет его, пока организации нет (R0.4.3).
func (s *Server) AcceptInvitation(ctx context.Context, req api.AcceptInvitationRequestObject) (api.AcceptInvitationResponseObject, error) {
	p, ok := authn.FromContext(ctx)
	if !ok {
		return nil, apperr.Wrap(apperr.Unauthenticated, errNoPrincipal)
	}
	// Учётная запись входа через корпоративного провайдера (R1.8.3)
	// привязана к его организации с первого входа (утверждение tenant_id
	// выставляет Keycloak по псевдониму провайдера), но участником она
	// становится только приняв приглашение — этой организации, что
	// проверяет модуль tenant по AccountTenantID.
	if p.TenantID != uuid.Nil && p.IdpAlias == "" {
		return nil, apperr.Wrap(apperr.Conflict, errHasOrganizationAccept)
	}
	resp, err := s.tenants.AcceptInvitation(ctx, tenantport.AcceptInvitationRequest{
		InvitationToken: req.Token, IdpSubjectID: p.UserID.String(), Email: p.Email, DisplayName: p.Name,
		AccountTenantID: p.TenantID,
	})
	if err != nil {
		return nil, err
	}
	return api.AcceptInvitation200JSONResponse(member(resp.Membership)), nil
}

// invitation — приглашение в типах контракта.
func invitation(inv tenantport.InvitationInfo) api.Invitation {
	return api.Invitation{
		Id:        inv.InvitationID.String(),
		Email:     openapi_types.Email(inv.Email),
		Role:      orgRole[inv.Role],
		Status:    invitationStatus[inv.Status],
		ExpiresAt: inv.ExpiresAt,
	}
}

var invitationStatus = map[tenantport.InvitationStatus]api.InvitationStatus{
	tenantport.InvitationPending:  api.InvitationStatusPending,
	tenantport.InvitationAccepted: api.InvitationStatusAccepted,
	tenantport.InvitationExpired:  api.InvitationStatusExpired,
	tenantport.InvitationRevoked:  api.InvitationStatusRevoked,
}

// member — участник в типах контракта.
func member(m tenantport.MembershipInfo) api.Member {
	out := api.Member{
		UserId:      m.UserID.String(),
		Email:       openapi_types.Email(m.Email),
		DisplayName: displayName(m.DisplayName),
		Status:      memberStatus[m.Status],
	}
	// Участник без роли уровня организации — поле отсутствует: его
	// область действия — площадки с ролями (R1.3.6).
	if role, ok := orgRole[m.Role]; ok {
		out.Role = &role
	}
	if !m.JoinedAt.IsZero() {
		joined := m.JoinedAt
		out.JoinedAt = &joined
	}
	return out
}

var memberStatus = map[tenantport.MemberStatus]api.MemberStatus{
	tenantport.MemberStatusInvited: api.MemberStatusInvited,
	tenantport.MemberStatusActive:  api.MemberStatusActive,
	tenantport.MemberStatusRemoved: api.MemberStatusRemoved,
}
