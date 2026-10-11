package httpin

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"alveola/api"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// ExportLinks — подписанная ссылка на архив выгрузки по адресу заявки
// (adapter/exportlink): until — срок хранения архива. Пустая строка без
// ошибки — архив уже истёк.
type ExportLinks interface {
	Link(ctx context.Context, uri string, until time.Time) (string, error)
}

// ListDataRequests — GET /organizations/{orgId}/data-requests (FR-48;
// x-required-permission organization.administer): заявки организации,
// новые первыми, с состоянием и сроками.
func (s *Server) ListDataRequests(ctx context.Context, req api.ListDataRequestsRequestObject) (api.ListDataRequestsResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	resp, err := s.tenants.ListDataRequests(ctx, tenantport.ListDataRequestsRequest{TenantID: tc.TenantID, Page: p})
	if err != nil {
		return nil, err
	}
	out := api.ListDataRequests200JSONResponse{Items: make([]api.DataRequest, 0, len(resp.Requests)),
		NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, r := range resp.Requests {
		out.Items = append(out.Items, s.dataRequest(ctx, r))
	}
	return out, nil
}

// errDeletionLater — удаление данных организации подключает R1.5.3.
var errDeletionLater = errors.New("httpin: удаление данных организации ещё не принимается")

// CreateDataRequest — POST /organizations/{orgId}/data-requests (FR-46,
// NFR-COMPL-1; US-205; x-required-permission organization.manage_billing —
// только Owner): заявка принята — 202 с заявкой и Location; исполняемая
// заявка того же вида уже есть — 202 с ней (повторный запрос не ставит
// второй). Доступна и заблокированной, и приостановленной организации:
// выгрузка — последнее, что у неё остаётся (FR-33, tenantctx).
func (s *Server) CreateDataRequest(ctx context.Context, req api.CreateDataRequestRequestObject) (api.CreateDataRequestResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermManageBilling)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	var info tenantport.DataRequestInfo
	switch req.Body.Kind {
	case api.CreateDataRequestJSONBodyKindExport:
		resp, err := s.tenants.RequestDataExport(ctx, tenantport.RequestDataExportRequest{TenantID: tc.TenantID,
			RequestedByUserID: tc.UserID})
		if err != nil {
			return nil, err
		}
		info = resp.Request
	case api.CreateDataRequestJSONBodyKindDeletion:
		return nil, &apperr.Error{Kind: apperr.Invalid, Err: errDeletionLater,
			Violations: []apperr.Violation{{Pointer: "/kind", Detail: "удаление данных организации ещё не принимается", Code: "unsupported"}}}
	default:
		return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/kind", Detail: "неизвестный вид заявки", Code: "invalid-enum"})
	}
	location := BaseURL + "/organizations/" + tc.TenantID.String() + "/data-requests/" + info.RequestID.String()
	return api.CreateDataRequest202JSONResponse{Body: s.dataRequest(ctx, info),
		Headers: api.CreateDataRequest202ResponseHeaders{Location: &location}}, nil
}

// GetDataRequest — GET /organizations/{orgId}/data-requests/{requestId}
// (FR-48; x-required-permission organization.administer). Чужая и
// несуществующая заявка — один ответ 404 (FR-51).
func (s *Server) GetDataRequest(ctx context.Context, req api.GetDataRequestRequestObject) (api.GetDataRequestResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	id, err := parseID(req.RequestId)
	if err != nil {
		return nil, err
	}
	resp, err := s.tenants.GetDataRequest(ctx, tenantport.GetDataRequestRequest{RequestID: id, TenantID: tc.TenantID})
	if err != nil {
		return nil, err
	}
	return api.GetDataRequest200JSONResponse(s.dataRequest(ctx, resp.Request)), nil
}

// dataKinds, dataStatuses — значения перечислений контракта.
var (
	dataKinds = map[tenantport.DataRequestKind]api.DataRequestKind{
		tenantport.DataRequestExport: api.DataRequestKindExport, tenantport.DataRequestDeletion: api.DataRequestKindDeletion,
	}
	dataStatuses = map[tenantport.DataRequestStatus]api.DataRequestStatus{
		tenantport.DataRequestPending:    api.DataRequestStatusPending,
		tenantport.DataRequestInProgress: api.DataRequestStatusInProgress,
		tenantport.DataRequestReady:      api.DataRequestStatusReady,
		tenantport.DataRequestCompleted:  api.DataRequestStatusCompleted,
		tenantport.DataRequestFailed:     api.DataRequestStatusFailed,
	}
)

// dataRequest — заявка в типах контракта. Ссылка на архив — только у
// готовой выгрузки и только если хранилище архивов подключено; отказ
// подписи ссылки — заявка без ссылки и предупреждение в журнал, а не
// отказ чтения состояния (FR-48: состояние наблюдаемо всегда).
func (s *Server) dataRequest(ctx context.Context, r tenantport.DataRequestInfo) api.DataRequest {
	out := api.DataRequest{Id: r.RequestID.String(), Kind: dataKinds[r.Kind], Status: dataStatuses[r.Status],
		RequestedAt: r.RequestedAt, DueAt: r.DueAt}
	if !r.CompletedAt.IsZero() {
		out.CompletedAt = &r.CompletedAt
	}
	if !r.ExportExpiresAt.IsZero() {
		out.ExportExpiresAt = &r.ExportExpiresAt
	}
	if r.FailureReason != "" {
		out.FailureReason = &r.FailureReason
	}
	if r.Status == tenantport.DataRequestReady && r.ExportURI != "" && s.exportLinks != nil {
		link, err := s.exportLinks.Link(ctx, r.ExportURI, r.ExportExpiresAt)
		switch {
		case err != nil:
			slog.WarnContext(ctx, "ссылка на архив выгрузки не выдана", "request_id", r.RequestID, "err", err)
		case link != "":
			out.ExportUri = &link
		}
	}
	return out
}
