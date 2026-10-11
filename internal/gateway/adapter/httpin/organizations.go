package httpin

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"alveola/api"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	tenantport "alveola/internal/tenant/port"
)

var (
	errHasOrganization = errors.New("httpin: пользователь уже состоит в организации")
	errNoBody          = errors.New("httpin: тело запроса обязательно")
)

// CreateOrganization — POST /organizations: регистрация организации
// аутентифицированным пользователем без организации (FR-1, US-101;
// x-required-permission authenticated-without-organization).
//
// Владелец — субъект токена; ownerEmail обязан совпадать с адресом его
// учётной записи: иначе организацию можно было бы создать на чужой адрес
// (контракт, описание операции). Тариф фиксирован — пробный. Организация
// создаётся в PENDING_VERIFICATION; привязку учётной записи к ней
// (утверждение tenant_id) и письмо подтверждения адреса выполняет
// Identity & Access по событию tenant.member.changed — асинхронно, поэтому
// клиент узнаёт организацию в GET /me после того, как токен сессии
// обновится (R0.9.2 повторяет GET /me).
//
// Повтор с тем же Idempotency-Key отдаёт сохранённый ответ (idem.Guard);
// повтор с новым ключом — 409: пользователь уже состоит в организации.
func (s *Server) CreateOrganization(ctx context.Context, req api.CreateOrganizationRequestObject) (api.CreateOrganizationResponseObject, error) {
	p, ok := authn.FromContext(ctx)
	if !ok {
		return nil, apperr.Wrap(apperr.Unauthenticated, errNoPrincipal)
	}
	if p.TenantID != uuid.Nil {
		return nil, apperr.Wrap(apperr.Conflict, errHasOrganization)
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	if !strings.EqualFold(strings.TrimSpace(string(req.Body.OwnerEmail)), p.Email) {
		return nil, apperr.InvalidInput(apperr.Violation{
			Pointer: "/ownerEmail", Detail: "адрес владельца должен совпадать с адресом учётной записи", Code: "owner-email-mismatch",
		})
	}
	plan := tenantport.PlanTrial
	if req.Body.Plan != nil && *req.Body.Plan != api.OrganizationCreateRequestPlanTrial {
		return nil, apperr.InvalidInput(apperr.Violation{
			Pointer: "/plan", Detail: "при регистрации доступен только пробный тариф", Code: "invalid-enum",
		})
	}
	resp, err := s.tenants.CreateTenant(ctx, tenantport.CreateTenantRequest{
		Name: req.Body.Name, Plan: plan, OwnerEmail: p.Email,
		OwnerUserID: p.UserID, OwnerDisplayName: p.Name,
	})
	if err != nil {
		return nil, err
	}
	return api.CreateOrganization201JSONResponse{Body: organization(resp.Tenant)}, nil
}

// organization — организация в типах контракта.
func organization(t tenantport.TenantInfo) api.Organization {
	out := api.Organization{
		Id:     t.TenantID.String(),
		Name:   t.Name,
		Plan:   api.OrganizationPlan(strings.ToLower(string(t.Plan))),
		Status: tenantStatus[t.Status],
	}
	if !t.CreatedAt.IsZero() {
		created := t.CreatedAt
		out.CreatedAt = &created
	}
	if !t.TrialEndsAt.IsZero() {
		ends := t.TrialEndsAt
		out.TrialEndsAt = &ends
	}
	return out
}

// tenantStatus — статус организации в перечне контракта (TenantStatus).
var tenantStatus = map[tenantport.Status]api.TenantStatus{
	tenantport.StatusPendingVerification: api.TenantStatusPendingVerification,
	tenantport.StatusTrial:               api.TenantStatusTrial,
	tenantport.StatusActive:              api.TenantStatusActive,
	tenantport.StatusPendingPayment:      api.TenantStatusPendingPayment,
	tenantport.StatusSuspendedNonpayment: api.TenantStatusSuspendedNonPayment,
	tenantport.StatusBlockedAdmin:        api.TenantStatusBlockedAdmin,
	tenantport.StatusPendingDeletion:     api.TenantStatusPendingDeletion,
}
