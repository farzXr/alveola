package httpin

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"alveola/api"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	tenantport "alveola/internal/tenant/port"
)

// errNoOrganization — у пользователя нет организации: данных платформы,
// кроме учётной записи у поставщика, у него нет.
var errNoOrganization = errors.New("httpin: у пользователя нет организации")

// subject — субъект персональных данных запроса и его организация из
// токена (x-required-permission self, R1.5.5). Маршруты /me не проходят
// tenantctx: права субъекта действуют и в заблокированной, и в
// приостановленной организации. Роль не проверяется вовсе: это законные
// права любого участника — с ролью организации, только с ролями площадок
// или без ролей. Правило «своё — любому участнику» (R1.3.8) здесь
// выполняется без Server.member: тот требует контекста tenantctx и хотя
// бы одной роли, а участие и «своё» обеспечивает модуль — заявкой с
// пользователем токена.
func (s *Server) subject(ctx context.Context) (authn.Principal, error) {
	p, ok := authn.FromContext(ctx)
	if !ok {
		return authn.Principal{}, apperr.Wrap(apperr.Unauthenticated, errNoPrincipal)
	}
	if p.TenantID == uuid.Nil {
		return authn.Principal{}, apperr.Wrap(apperr.NotFound, errNoOrganization)
	}
	return p, nil
}

// ExportOwnData — POST /me/export (FR-48a; US-106; x-required-permission
// self): заявка субъекта на выгрузку его данных — 202 со сроком 12 дней
// и Location; исполняемая уже есть — 202 с ней.
func (s *Server) ExportOwnData(ctx context.Context, _ api.ExportOwnDataRequestObject) (api.ExportOwnDataResponseObject, error) {
	p, err := s.subject(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := s.tenants.RequestSubjectExport(ctx, tenantport.RequestSubjectRequest{TenantID: p.TenantID, UserID: p.UserID})
	if err != nil {
		return nil, err
	}
	location := BaseURL + "/me/data-requests/" + resp.Request.RequestID.String()
	return api.ExportOwnData202JSONResponse{Body: s.dataRequest(ctx, resp.Request),
		Headers: api.ExportOwnData202ResponseHeaders{Location: &location}}, nil
}

// DeleteOwnProfile — DELETE /me (FR-48a; US-106; x-required-permission
// self): заявка субъекта на уничтожение его данных — 202; в той же
// транзакции он покидает организацию (учётная запись отключается, сессии
// завершаются, профиль обезличивается, каналы отзываются). Единственный
// владелец — 409 с пояснением (FR-50).
func (s *Server) DeleteOwnProfile(ctx context.Context, _ api.DeleteOwnProfileRequestObject) (api.DeleteOwnProfileResponseObject, error) {
	p, err := s.subject(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := s.tenants.RequestSubjectDeletion(ctx, tenantport.RequestSubjectRequest{TenantID: p.TenantID, UserID: p.UserID})
	if err != nil {
		return nil, err
	}
	return api.DeleteOwnProfile202JSONResponse(s.dataRequest(ctx, resp.Request)), nil
}

// GetOwnDataRequest — GET /me/data-requests/{requestId} (FR-48a;
// x-required-permission self): только своя заявка субъекта; заявка
// другого пользователя и заявка организации — 404, как несуществующая.
func (s *Server) GetOwnDataRequest(ctx context.Context, req api.GetOwnDataRequestRequestObject) (api.GetOwnDataRequestResponseObject, error) {
	p, err := s.subject(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parseID(req.RequestId)
	if err != nil {
		return nil, err
	}
	resp, err := s.tenants.GetDataRequest(ctx, tenantport.GetDataRequestRequest{RequestID: id, TenantID: p.TenantID})
	if err != nil {
		return nil, err
	}
	if resp.Request.SubjectUserID != p.UserID {
		return nil, apperr.Wrap(apperr.NotFound, errNotOwnRequest)
	}
	return api.GetOwnDataRequest200JSONResponse(s.dataRequest(ctx, resp.Request)), nil
}

// errNotOwnRequest — заявка не субъекта запроса: ответ как для
// несуществующей (FR-51).
var errNotOwnRequest = errors.New("httpin: заявка не найдена")
