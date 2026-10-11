package httpin

import (
	"context"
	"errors"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"alveola/api"
	"alveola/internal/gateway/app/session"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	tenantport "alveola/internal/tenant/port"
)

var errNoPrincipal = errors.New("httpin: запрос не аутентифицирован")

// GetCurrentUser — GET /me: кто вошёл, его организация. Единственный
// способ веб-клиента узнать, есть ли сессия: кука HttpOnly, и JavaScript её
// не видит (R0.9.1).
//
// Сведения о пользователе — из проверенного токена (сессии либо
// заголовка), название организации и роль (для отображения) — из модуля
// tenant. Пользователь без организации (учётная запись создана,
// организация ещё не зарегистрирована) получает ответ без organizationId
// и orgRole (контракт v1.3.2): ему доступны регистрация организации и
// приём приглашения.
//
// Пока у сессии нет организации или адрес не подтверждён, токены сессии
// обновляются на каждом запросе (R0.4.3): организация появляется в токене
// после регистрации асинхронно, а подтверждение адреса выполняется вне
// платформы — по ссылке из письма. Обновлённый токен с email_verified
// переводит организацию владельца в пробный период (Confirmer).
func (s *Server) GetCurrentUser(ctx context.Context, _ api.GetCurrentUserRequestObject) (api.GetCurrentUserResponseObject, error) {
	p, ok := authn.FromContext(ctx)
	if !ok {
		return nil, apperr.Wrap(apperr.Unauthenticated, errNoPrincipal)
	}
	if sess, ok := session.FromContext(ctx); ok && s.sessions != nil && (p.TenantID == uuid.Nil || !p.EmailVerified) {
		if _, fresh, err := s.sessions.Refresh(ctx, sess); err == nil {
			p = fresh
		} else if apperr.Is(err, apperr.Unauthenticated) {
			return nil, err
		}
	}
	if s.confirmer != nil {
		s.confirmer.ConfirmIfVerified(ctx, p)
	}
	verified := p.EmailVerified
	out := api.CurrentUser{
		UserId:        p.UserID,
		Email:         openapi_types.Email(p.Email),
		EmailVerified: &verified,
	}
	if p.Name != "" {
		name := p.Name
		out.DisplayName = &name
	}
	if p.TenantID != uuid.Nil {
		t, err := s.tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: p.TenantID})
		switch {
		case err == nil:
			id, name := t.Tenant.TenantID, t.Tenant.Name
			out.OrganizationId, out.OrganizationName = &id, &name
			scope, err := s.tenants.GetEffectiveScope(ctx, tenantport.GetEffectiveScopeRequest{TenantID: p.TenantID, UserID: p.UserID})
			if err != nil {
				return nil, err
			}
			if role, ok := orgRole[scope.Scope.OrgRole]; ok {
				out.OrgRole = &role
			}
		case apperr.Is(err, apperr.NotFound):
			// Организация из токена удалена: пользователь — без
			// организации, пока токен не обновится.
		default:
			return nil, err
		}
	}
	return api.GetCurrentUser200JSONResponse(out), nil
}

// orgRole — роль организации в перечне контракта (Role).
var orgRole = map[tenantport.OrgRole]api.Role{
	tenantport.RoleOwner:    api.RoleOwner,
	tenantport.RoleAdmin:    api.RoleAdmin,
	tenantport.RoleOperator: api.RoleOperator,
	tenantport.RoleViewer:   api.RoleViewer,
}
