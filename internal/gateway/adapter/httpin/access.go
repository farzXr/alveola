package httpin

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"alveola/api"
	"alveola/internal/gateway/app/tenantctx"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// authorize — контекст организации маршрута с {orgId} и проверка права p
// операции на организацию (x-required-permission контракта;
// authz.Require: ресурс вне области действия — 404, в области, но право
// не у роли — 403). Право проверяется на каждый запрос по роли из
// tenants.users (R0.4.3).
func (s *Server) authorize(ctx context.Context, p authz.Permission) (tenantctx.Context, error) {
	tc, err := tenantctx.Require(ctx)
	if err != nil {
		return tenantctx.Context{}, err
	}
	if err := authz.Require(ctx, s.authz, authz.Subject{TenantID: tc.TenantID, UserID: tc.UserID},
		p, authz.Organization(tc.TenantID)); err != nil {
		return tenantctx.Context{}, err
	}
	return tc, nil
}

var errBadLimit = errors.New("httpin: limit вне диапазона 1…200")

// page — параметры страницы перечня (Cursor, Limit контракта). Limit
// вне 1…200 — 400: генератор не проверяет minimum и maximum схемы, а
// проверка схемы контракта отвергает такое значение (Schemathesis,
// негативный проход).
func page(cursor *string, limit *int) (tenantport.PageRequest, error) {
	var p tenantport.PageRequest
	if cursor != nil {
		p.Cursor = *cursor
	}
	if limit != nil {
		if *limit < 1 || *limit > 200 {
			return tenantport.PageRequest{}, apperr.Wrap(apperr.BadRequest, errBadLimit)
		}
		p.Limit = int32(*limit) // #nosec G115 -- диапазон проверен выше
	}
	return p, nil
}

// nextCursor — курсор следующей страницы в контракте: пусто — null.
func nextCursor(c string) *string {
	if c == "" {
		return nil
	}
	return &c
}

// parseRole — роль контракта (owner…viewer) в перечне порта.
func parseRole(r api.Role) (tenantport.OrgRole, bool) {
	for role, v := range orgRole {
		if v == r {
			return role, true
		}
	}
	return "", false
}

// parseID — идентификатор ресурса из пути. Неразбираемый идентификатор —
// NotFound, а не 400: ресурса с таким идентификатором нет, и ответ не
// отличается от ответа для чужого (FR-51).
func parseID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(strings.TrimSpace(s))
	if err != nil {
		return uuid.Nil, apperr.Wrap(apperr.NotFound, errors.New("httpin: неразбираемый идентификатор ресурса"))
	}
	return id, nil
}
