package httpin

import (
	"context"
	"errors"
	"strings"

	"alveola/api"
	"alveola/internal/gateway/app/support"
	"alveola/internal/platform/apperr"
	tenantport "alveola/internal/tenant/port"
)

// errNoConsole — сервер собран без консоли поддержки (Deps.Support):
// операции /support/** обслуживает только слушатель консоли.
var errNoConsole = errors.New("httpin: консоль поддержки на этом слушателе не обслуживается")

// console — консоль поддержки и оператор запроса. Без консоли — 404, как
// у нереализованной операции: клиентский слушатель маршрутов /support/**
// не регистрирует вовсе (IsSupport), это — вторая линия.
func (s *Server) console(ctx context.Context) (*support.Console, support.Operator, error) {
	if s.support == nil {
		return nil, support.Operator{}, apperr.Wrap(apperr.NotFound, errNoConsole)
	}
	op, err := support.OperatorFrom(ctx)
	if err != nil {
		return nil, support.Operator{}, err
	}
	return s.support, op, nil
}

// SupportListOrganizations — GET /support/organizations: перечень
// организаций платформы со статусом, тарифом и счётчиками (FR-32,
// US-701; x-required-permission platform:support — staff.Middleware).
// Только метаданные: показаний и персональных данных участников в ответе
// нет по построению (support.OrganizationSummary).
func (s *Server) SupportListOrganizations(ctx context.Context, req api.SupportListOrganizationsRequestObject) (api.SupportListOrganizationsResponseObject, error) {
	c, op, err := s.console(ctx)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	f := support.OrganizationFilter{Cursor: p.Cursor, Limit: p.Limit}
	if req.Params.Query != nil {
		f.Query = strings.TrimSpace(*req.Params.Query)
	}
	if req.Params.Status != nil {
		for _, st := range *req.Params.Status {
			ps, ok := parseTenantStatus(st)
			if !ok {
				return nil, apperr.Wrap(apperr.BadRequest, errBadStatus)
			}
			f.Statuses = append(f.Statuses, ps)
		}
	}
	items, next, err := c.ListOrganizations(ctx, op, f)
	if err != nil {
		return nil, err
	}
	out := api.SupportOrganizationList{Items: make([]api.SupportOrganization, 0, len(items)), NextCursor: nextCursor(next)}
	for _, o := range items {
		out.Items = append(out.Items, supportOrganization(o))
	}
	return api.SupportListOrganizations200JSONResponse(out), nil
}

// errBadStatus — статус организации не из перечня контракта.
var errBadStatus = errors.New("httpin: неизвестный статус организации")

// parseTenantStatus — статус контракта в перечне порта.
func parseTenantStatus(st api.TenantStatus) (tenantport.Status, bool) {
	for ps, v := range tenantStatus {
		if v == st {
			return ps, true
		}
	}
	return "", false
}

// supportOrganization — сводка организации консоли в типе контракта.
func supportOrganization(o support.OrganizationSummary) api.SupportOrganization {
	devices, users := int(o.DeviceCount), int(o.UserCount)
	overridden, created := o.LimitsOverridden, o.CreatedAt.UTC()
	return api.SupportOrganization{
		Id: o.ID.String(), Name: o.Name, Plan: api.SupportOrganizationPlan(strings.ToLower(string(o.Plan))),
		Status: tenantStatus[o.Status], DeviceCount: &devices, UserCount: &users,
		LimitsOverridden: &overridden, CreatedAt: &created,
	}
}
