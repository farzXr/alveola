package httpin

import (
	"context"
	"errors"
	"slices"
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

// errNoScope — у субъекта нет ни роли уровня организации, ни ролей на
// площадках: организация вне его области действия.
var errNoScope = errors.New("httpin: организация вне области действия субъекта")

// scoped — контекст организации и область действия субъекта по праву
// view для перечней (FR-10a, FR-57; authorization-model.md, раздел 3:
// для list-эндпоинтов — AccessibleSites, а не Check на каждый элемент).
// Роль уровня организации — OrgWide; только роли на площадках — их
// перечень (R1.3.6); ни того ни другого — 404, как у authorize: перечень
// организации — операция с x-required-permission organization.view, а
// носителю роли площадки виден его срез.
func (s *Server) scoped(ctx context.Context) (tenantctx.Context, authz.SiteScope, error) {
	tc, err := tenantctx.Require(ctx)
	if err != nil {
		return tenantctx.Context{}, authz.SiteScope{}, err
	}
	sc, err := s.authz.AccessibleSites(ctx, authz.Subject{TenantID: tc.TenantID, UserID: tc.UserID}, authz.PermView)
	if err != nil {
		return tenantctx.Context{}, authz.SiteScope{}, err
	}
	if !sc.OrgWide && len(sc.SiteIDs) == 0 {
		return tenantctx.Context{}, authz.SiteScope{}, apperr.Wrap(apperr.NotFound, errNoScope)
	}
	return tc, sc, nil
}

// member — контекст организации для операций над своим ресурсом
// пользователя (x-required-permission self: свои каналы оповещений и
// параметры push-подписки). Их выполняет любой участник организации —
// с ролью организации или хотя бы одной площадки (SA/10-role-policy.md:
// «настройка своих каналов связи» — «своё» у всех ролей; FR-28a). Участие
// — та же область действия, что у перечней (scoped): ни роли организации,
// ни ролей на площадках — 404. Право organization.view здесь не годится:
// носителю только ролей площадок оно отвечало 404, и подписаться на
// оповещения он не мог (R1.3.8). «Своё» обеспечивает модуль — запросом с
// пользователем токена: ресурс другого пользователя неотличим от
// несуществующего.
func (s *Server) member(ctx context.Context) (tenantctx.Context, error) {
	tc, _, err := s.scoped(ctx)
	return tc, err
}

// siteFilter — отбор по площадкам запроса в пределах области sc
// (принудительное сужение на сервере, FR-10a, FR-57): у роли организации —
// как в запросе; у роли площадки — запрошенные площадки, пересечённые с
// доступными (без отбора — все доступные), а нераспределённые — никогда.
// ok = false — пересечение пусто: перечень пуст без обращения к модулю.
func siteFilter(sc authz.SiteScope, requested []uuid.UUID, unassigned bool) (ids []uuid.UUID, includeUnassigned, ok bool) {
	if sc.OrgWide {
		return requested, unassigned, true
	}
	if len(requested) == 0 {
		return slices.Clone(sc.SiteIDs), false, true
	}
	for _, id := range requested {
		if slices.Contains(sc.SiteIDs, id) && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, false, len(ids) > 0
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
