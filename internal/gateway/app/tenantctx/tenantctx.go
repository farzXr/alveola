// Package tenantctx — контекст организации запроса (C4 L4
// 10a/05-tenant-context.puml): сверка {orgId} пути с организацией
// субъекта.
//
// Объём R0.3.7 — сверка. Проверка состояния организации (приостановлена,
// заблокирована: statusCheckRule) и тариф в контексте — R0.4.x, вместе с
// регистрацией организаций пользователями; тогда же сверка станет
// middleware (Binder.Middleware).
package tenantctx

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
)

// Context — организация и пользователь запроса.
type Context struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
}

var (
	errNoPrincipal = errors.New("tenantctx: запрос не аутентифицирован")
	errOutOfScope  = errors.New("tenantctx: организация пути не совпадает с организацией субъекта")
)

// Bind сверяет orgID из пути с организацией субъекта запроса.
//
// Единственный источник tenant_id — субъект (00-conventions.md, раздел
// 9); параметр пути только сверяется с ним. Несовпадение, неразбираемый
// идентификатор и субъект без организации — apperr.NotFound, а не
// Forbidden: 403 подтвердил бы существование чужой организации (FR-51,
// tenant-isolation.md, раздел 7), и ответ на чужой orgId обязан
// совпадать с ответом на несуществующий.
func Bind(ctx context.Context, orgID string) (Context, error) {
	p, ok := authn.FromContext(ctx)
	if !ok {
		return Context{}, apperr.Wrap(apperr.Unauthenticated, errNoPrincipal)
	}
	id, err := uuid.Parse(orgID)
	if err != nil || p.TenantID == uuid.Nil || id != p.TenantID {
		return Context{}, apperr.Wrap(apperr.NotFound, errOutOfScope)
	}
	return Context{TenantID: p.TenantID, UserID: p.UserID}, nil
}
