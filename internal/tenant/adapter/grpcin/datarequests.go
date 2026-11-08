package grpcin

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/grpc/metadata"

	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/port"
)

// RequestDataExport — RPC.
func (s *Server) RequestDataExport(ctx context.Context, in *v1.RequestDataExportRequest) (*v1.RequestDataExportResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.RequestDataExportRequest) (port.RequestDataExportRequest, error) {
		var out port.RequestDataExportRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetRequestedByUserId(), Into: &out.RequestedByUserID})
		return out, err
	}, func(r port.RequestDataExportRequest) uuid.UUID { return r.TenantID }, s.tenants.RequestDataExport,
		func(r port.RequestDataExportResponse) *v1.RequestDataExportResponse {
			return &v1.RequestDataExportResponse{Request: EncDataRequest(&r.Request), Created: r.Created}
		})
}

// GetDataRequest — RPC.
func (s *Server) GetDataRequest(ctx context.Context, in *v1.GetDataRequestRequest) (*v1.GetDataRequestResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetDataRequestRequest) (port.GetDataRequestRequest, error) {
		var out port.GetDataRequestRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetRequestId(), Into: &out.RequestID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.GetDataRequestRequest) uuid.UUID { return r.TenantID }, s.tenants.GetDataRequest,
		func(r port.GetDataRequestResponse) *v1.GetDataRequestResponse {
			return &v1.GetDataRequestResponse{Request: EncDataRequest(&r.Request)}
		})
}

// ListDataRequests — RPC. Метод в SystemMethods: пустой tenant_id —
// служебный перебор всех организаций планировщиком (И-6), вызов без
// заголовка. С tenant_id заголовок обязан совпасть с ним, как у
// grpcx.Handle; заголовок при пустом tenant_id — вызов от имени
// организации, просящий все организации, — отвергается.
func (s *Server) ListDataRequests(ctx context.Context, in *v1.ListDataRequestsRequest) (*v1.ListDataRequestsResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.ListDataRequestsRequest) (port.ListDataRequestsRequest, error) {
		out := port.ListDataRequestsRequest{Statuses: DataRequestStatuses.PortAll(in.GetStatuses()), Page: decPage(in.GetPage())}
		if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID}); err != nil {
			return out, err
		}
		return out, headerMatches(ctx, out.TenantID)
	}, s.tenants.ListDataRequests, func(r port.ListDataRequestsResponse) *v1.ListDataRequestsResponse {
		out := &v1.ListDataRequestsResponse{Requests: make([]*v1.DataRequest, 0, len(r.Requests)),
			Page: encPageResponse(r.Page)}
		for i := range r.Requests {
			out.Requests = append(out.Requests, EncDataRequest(&r.Requests[i]))
		}
		return out
	})
}

// headerMatches — правило grpcx.CheckTenant для метода из SystemMethods:
// перехватчик заголовок такого метода не разбирает. body = uuid.Nil —
// вызов поперёк организаций, заголовка быть не должно.
func headerMatches(ctx context.Context, body uuid.UUID) error {
	md, _ := metadata.FromIncomingContext(ctx) //nolint:errcheck // нет метаданных — пустой перечень
	vals := md.Get(grpcx.TenantHeader)
	if body == uuid.Nil {
		if len(vals) == 0 {
			return nil
		}
		return apperr.New(apperr.Forbidden, "перебор всех организаций вызывается без заголовка x-tenant-id")
	}
	if len(vals) == 1 {
		if h, err := uuid.Parse(vals[0]); err == nil && h == body {
			return nil
		}
	}
	return apperr.New(apperr.Forbidden, "организация заголовка x-tenant-id не совпадает с телом запроса")
}

// UpdateDataRequestStatus — RPC.
func (s *Server) UpdateDataRequestStatus(ctx context.Context, in *v1.UpdateDataRequestStatusRequest) (*v1.UpdateDataRequestStatusResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.UpdateDataRequestStatusRequest) (port.UpdateDataRequestStatusRequest, error) {
		out := port.UpdateDataRequestStatusRequest{Status: DataRequestStatuses.Port(in.GetStatus()),
			ExportURI: in.GetExportUri(), ExportExpiresAt: grpcx.Time(in.GetExportExpiresAt()),
			FailureReason: in.GetFailureReason(), Steps: decSteps(in.GetSteps())}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetRequestId(), Into: &out.RequestID})
		return out, err
	}, func(r port.UpdateDataRequestStatusRequest) uuid.UUID { return r.TenantID }, s.tenants.UpdateDataRequestStatus,
		func(r port.UpdateDataRequestStatusResponse) *v1.UpdateDataRequestStatusResponse {
			return &v1.UpdateDataRequestStatusResponse{Request: EncDataRequest(&r.Request)}
		})
}

// RequestDataDeletion — RPC.
func (s *Server) RequestDataDeletion(ctx context.Context, in *v1.RequestDataDeletionRequest) (*v1.RequestDataDeletionResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.RequestDataDeletionRequest) (port.RequestDataDeletionRequest, error) {
		out := port.RequestDataDeletionRequest{ConfirmationPhrase: in.GetConfirmationPhrase()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetRequestedByUserId(), Into: &out.RequestedByUserID})
		return out, err
	}, func(r port.RequestDataDeletionRequest) uuid.UUID { return r.TenantID }, s.tenants.RequestDataDeletion,
		func(r port.RequestDataDeletionResponse) *v1.RequestDataDeletionResponse {
			return &v1.RequestDataDeletionResponse{Request: EncDataRequest(&r.Request), Created: r.Created}
		})
}

// PurgeTenantData — RPC.
func (s *Server) PurgeTenantData(ctx context.Context, in *v1.PurgeTenantDataRequest) (*v1.PurgeTenantDataResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.PurgeTenantDataRequest) (port.PurgeTenantDataRequest, error) {
		out := port.PurgeTenantDataRequest{Part: PurgeParts.Port(in.GetPart())}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDataRequestId(), Into: &out.DataRequestID})
		return out, err
	}, func(r port.PurgeTenantDataRequest) uuid.UUID { return r.TenantID }, s.tenants.PurgeTenantData,
		func(r port.PurgeTenantDataResponse) *v1.PurgeTenantDataResponse {
			return &v1.PurgeTenantDataResponse{DeletedRows: r.DeletedRows}
		})
}

// ReplayDeletion — RPC: организация — из записи журнала уничтожений,
// вызов от её имени.
func (s *Server) ReplayDeletion(ctx context.Context, in *v1.ReplayDeletionRequest) (*v1.ReplayDeletionResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.ReplayDeletionRequest) (port.ReplayDeletionRequest, error) {
		out := port.ReplayDeletionRequest{RequestedAt: grpcx.Time(in.GetRequestedAt())}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetRequestId(), Into: &out.RequestID})
		return out, err
	}, func(r port.ReplayDeletionRequest) uuid.UUID { return r.TenantID }, s.tenants.ReplayDeletion,
		func(r port.ReplayDeletionResponse) *v1.ReplayDeletionResponse {
			return &v1.ReplayDeletionResponse{Request: EncDataRequest(&r.Request), Created: r.Created}
		})
}

// RequestSubjectExport — RPC.
func (s *Server) RequestSubjectExport(ctx context.Context, in *v1.RequestSubjectExportRequest) (*v1.RequestSubjectExportResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.RequestSubjectExportRequest) (port.RequestSubjectRequest, error) {
		return decSubject(in.GetTenantId(), in.GetUserId())
	}, func(r port.RequestSubjectRequest) uuid.UUID { return r.TenantID }, s.tenants.RequestSubjectExport,
		func(r port.RequestSubjectResponse) *v1.RequestSubjectExportResponse {
			return &v1.RequestSubjectExportResponse{Request: EncDataRequest(&r.Request), Created: r.Created}
		})
}

// RequestSubjectDeletion — RPC.
func (s *Server) RequestSubjectDeletion(ctx context.Context, in *v1.RequestSubjectDeletionRequest) (*v1.RequestSubjectDeletionResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.RequestSubjectDeletionRequest) (port.RequestSubjectRequest, error) {
		return decSubject(in.GetTenantId(), in.GetUserId())
	}, func(r port.RequestSubjectRequest) uuid.UUID { return r.TenantID }, s.tenants.RequestSubjectDeletion,
		func(r port.RequestSubjectResponse) *v1.RequestSubjectDeletionResponse {
			return &v1.RequestSubjectDeletionResponse{Request: EncDataRequest(&r.Request), Created: r.Created}
		})
}

func decSubject(tenantID, userID string) (port.RequestSubjectRequest, error) {
	var out port.RequestSubjectRequest
	err := grpcx.ParseIDs(grpcx.IDField{Value: tenantID, Into: &out.TenantID},
		grpcx.IDField{Value: userID, Into: &out.UserID})
	return out, err
}

// EncDataRequest — заявка в контракте (общая с клиентом). Заявитель —
// пользователь (Actor с user_id); обезличенный — без requested_by.
func EncDataRequest(r *port.DataRequestInfo) *v1.DataRequest {
	return &v1.DataRequest{RequestId: grpcx.IDString(r.RequestID), TenantId: grpcx.IDString(r.TenantID),
		Kind: DataRequestKinds.Wire(r.Kind), Status: DataRequestStatuses.Wire(r.Status), ExportUri: r.ExportURI,
		ExportExpiresAt: grpcx.Timestamp(r.ExportExpiresAt), RequestedAt: grpcx.Timestamp(r.RequestedAt),
		DueAt: grpcx.Timestamp(r.DueAt), CompletedAt: grpcx.Timestamp(r.CompletedAt),
		RequestedBy: UserActor(r.RequestedByUserID), FailureReason: r.FailureReason, Steps: EncSteps(r.Steps),
		SubjectUserId: grpcx.IDString(r.SubjectUserID)}
}

// DecDataRequest — заявка в типах порта (общая с клиентом).
func DecDataRequest(r *v1.DataRequest) (port.DataRequestInfo, error) {
	out := port.DataRequestInfo{Kind: DataRequestKinds.Port(r.GetKind()), Status: DataRequestStatuses.Port(r.GetStatus()),
		ExportURI: r.GetExportUri(), ExportExpiresAt: grpcx.Time(r.GetExportExpiresAt()),
		RequestedAt: grpcx.Time(r.GetRequestedAt()), DueAt: grpcx.Time(r.GetDueAt()),
		CompletedAt: grpcx.Time(r.GetCompletedAt()), FailureReason: r.GetFailureReason(), Steps: decSteps(r.GetSteps())}
	err := RespIDs(grpcx.IDField{Value: r.GetRequestId(), Into: &out.RequestID},
		grpcx.IDField{Value: r.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: r.GetRequestedBy().GetUserId(), Into: &out.RequestedByUserID},
		grpcx.IDField{Value: r.GetSubjectUserId(), Into: &out.SubjectUserID})
	return out, err
}

// EncSteps — шаги саги удаления в контракте (общие с клиентом).
func EncSteps(steps []port.DeletionStep) []*v1.DeletionStep {
	if len(steps) == 0 {
		return nil
	}
	out := make([]*v1.DeletionStep, 0, len(steps))
	for _, st := range steps {
		w := &v1.DeletionStep{Owner: st.Owner, Status: DeletionStepStatuses.Wire(st.Status),
			FailureReason: st.FailureReason, Attempts: st.Attempts}
		if st.CompletedAt != nil {
			w.CompletedAt = grpcx.Timestamp(*st.CompletedAt)
		}
		out = append(out, w)
	}
	return out
}

// decSteps — шаги в типах порта; пусто — nil: в UpdateDataRequestStatus
// пустой перечень контракта значит «шаги не меняются» (port: nil).
func decSteps(steps []*v1.DeletionStep) []port.DeletionStep {
	if len(steps) == 0 {
		return nil
	}
	out := make([]port.DeletionStep, 0, len(steps))
	for _, st := range steps {
		ps := port.DeletionStep{Owner: st.GetOwner(), Status: DeletionStepStatuses.Port(st.GetStatus()),
			FailureReason: st.GetFailureReason(), Attempts: st.GetAttempts()}
		if ts := st.GetCompletedAt(); ts != nil {
			at := ts.AsTime()
			ps.CompletedAt = &at
		}
		out = append(out, ps)
	}
	return out
}
