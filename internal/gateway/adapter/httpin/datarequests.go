package httpin

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"alveola/api"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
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

// CreateDataRequest — POST /organizations/{orgId}/data-requests (FR-46,
// FR-47, NFR-COMPL-1; US-205; x-required-permission
// organization.manage_billing — только Owner): заявка принята — 202 с
// заявкой и Location; исполняемая заявка того же вида уже есть — 202 с
// ней (повторный запрос не ставит второй). Выгрузка доступна и
// заблокированной, и приостановленной организации (FR-33, tenantctx);
// удаление (R1.5.3) — со вторым фактором (FR-2a) и фразой
// подтверждения — названием организации (422 /confirmationPhrase);
// заблокированной организации — 403 tenant-blocked.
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
		// FR-2a: удаление данных организации необратимо — второй фактор не
		// старше 15 минут (authn.StaffPolicy), иначе 401 с параметрами
		// повторной аутентификации, а не отказ. Проверка здесь, а не
		// обёрткой маршрута (Options.StepUp): маршрут общий с выгрузкой,
		// которой второй фактор не нужен.
		p, ok := authn.FromContext(ctx)
		if !ok {
			return nil, apperr.Wrap(apperr.Unauthenticated, errNoPrincipal)
		}
		if err := authn.StaffPolicy.Check(p, s.clock.Now()); err != nil {
			return nil, err
		}
		phrase := ""
		if req.Body.ConfirmationPhrase != nil {
			phrase = *req.Body.ConfirmationPhrase
		}
		resp, err := s.tenants.RequestDataDeletion(ctx, tenantport.RequestDataDeletionRequest{TenantID: tc.TenantID,
			RequestedByUserID: tc.UserID, ConfirmationPhrase: phrase})
		if err != nil {
			return nil, err
		}
		info = resp.Request
	default:
		return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/kind", Detail: "неизвестный вид заявки", Code: "invalid-enum"})
	}
	location := BaseURL + "/organizations/" + tc.TenantID.String() + "/data-requests/" + info.RequestID.String()
	return api.CreateDataRequest202JSONResponse{Body: s.dataRequest(ctx, info),
		Headers: api.CreateDataRequest202ResponseHeaders{Location: &location}}, nil
}

// GetDataRequest — GET /organizations/{orgId}/data-requests/{requestId}
// (FR-48; x-required-permission organization.administer). Чужая и
// несуществующая заявка — один ответ 404 (FR-51); заявка субъекта
// (R1.5.5) — тоже.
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
	if resp.Request.SubjectUserID != uuid.Nil {
		// Заявка субъекта (R1.5.5) — не заявка организации: её видит
		// только сам субъект (GET /me/data-requests/{requestId}).
		return nil, apperr.Wrap(apperr.NotFound, errNotOwnRequest)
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
	stepStatuses = map[tenantport.DeletionStepStatus]api.DeletionStepStatus{
		tenantport.DeletionStepPending: api.DeletionStepStatusPending,
		tenantport.DeletionStepDone:    api.DeletionStepStatusDone,
		tenantport.DeletionStepFailed:  api.DeletionStepStatusFailed,
		tenantport.DeletionStepSkipped: api.DeletionStepStatusSkipped,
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
	if len(r.Steps) > 0 {
		steps := make([]api.DeletionStep, 0, len(r.Steps))
		for _, st := range r.Steps {
			step := api.DeletionStep{Owner: st.Owner, Status: stepStatuses[st.Status], Attempts: int(st.Attempts),
				CompletedAt: st.CompletedAt}
			if st.FailureReason != "" {
				step.FailureReason = &st.FailureReason
			}
			steps = append(steps, step)
		}
		out.Steps = &steps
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
