package grpcclient

import (
	"context"

	"github.com/google/uuid"

	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/adapter/grpcin"
	"alveola/internal/tenant/port"
)

// request — ответ «заявка и признак создания» в типах порта.
func request(in interface {
	GetRequest() *v1.DataRequest
	GetCreated() bool
}) (port.DataRequestInfo, bool, error) {
	r, err := grpcin.DecDataRequest(in.GetRequest())
	return r, in.GetCreated(), err
}

// RequestDataExport — порт.
func (c *Client) RequestDataExport(ctx context.Context, r port.RequestDataExportRequest) (port.RequestDataExportResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.RequestDataExportRequest) *v1.RequestDataExportRequest {
		return &v1.RequestDataExportRequest{TenantId: grpcx.IDString(r.TenantID),
			RequestedByUserId: grpcx.IDString(r.RequestedByUserID)}
	}, c.rpc.RequestDataExport, func(in *v1.RequestDataExportResponse) (port.RequestDataExportResponse, error) {
		req, created, err := request(in)
		return port.RequestDataExportResponse{Request: req, Created: created}, err
	})
}

// GetDataRequest — порт.
func (c *Client) GetDataRequest(ctx context.Context, r port.GetDataRequestRequest) (port.GetDataRequestResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetDataRequestRequest) *v1.GetDataRequestRequest {
		return &v1.GetDataRequestRequest{RequestId: grpcx.IDString(r.RequestID), TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.GetDataRequest, func(in *v1.GetDataRequestResponse) (port.GetDataRequestResponse, error) {
		req, err := grpcin.DecDataRequest(in.GetRequest())
		return port.GetDataRequestResponse{Request: req}, err
	})
}

// ListDataRequests — порт. Пустой TenantID — служебный перебор всех
// организаций: вызов без x-tenant-id.
func (c *Client) ListDataRequests(ctx context.Context, r port.ListDataRequestsRequest) (port.ListDataRequestsResponse, error) {
	enc := func(r port.ListDataRequestsRequest) *v1.ListDataRequestsRequest {
		return &v1.ListDataRequestsRequest{TenantId: grpcx.IDString(r.TenantID),
			Statuses: grpcin.DataRequestStatuses.WireAll(r.Statuses), Page: grpcin.EncPage(r.Page)}
	}
	dec := func(in *v1.ListDataRequestsResponse) (port.ListDataRequestsResponse, error) {
		out := port.ListDataRequestsResponse{Requests: make([]port.DataRequestInfo, 0, len(in.GetRequests())),
			Page: port.PageResponse{NextCursor: in.GetPage().GetNextCursor()}}
		for _, d := range in.GetRequests() {
			req, err := grpcin.DecDataRequest(d)
			if err != nil {
				return port.ListDataRequestsResponse{}, err
			}
			out.Requests = append(out.Requests, req)
		}
		return out, nil
	}
	if r.TenantID == uuid.Nil {
		return grpcx.InvokeSystem(ctx, r, enc, c.rpc.ListDataRequests, dec)
	}
	return grpcx.Invoke(ctx, r.TenantID, r, enc, c.rpc.ListDataRequests, dec)
}

// UpdateDataRequestStatus — порт. Steps = nil и пустой перечень в
// контракте неразличимы: оба значат «шаги не меняются».
func (c *Client) UpdateDataRequestStatus(ctx context.Context, r port.UpdateDataRequestStatusRequest) (port.UpdateDataRequestStatusResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.UpdateDataRequestStatusRequest) *v1.UpdateDataRequestStatusRequest {
		return &v1.UpdateDataRequestStatusRequest{TenantId: grpcx.IDString(r.TenantID), RequestId: grpcx.IDString(r.RequestID),
			Status: grpcin.DataRequestStatuses.Wire(r.Status), ExportUri: r.ExportURI,
			ExportExpiresAt: grpcx.Timestamp(r.ExportExpiresAt), FailureReason: r.FailureReason,
			Steps: grpcin.EncSteps(r.Steps)}
	}, c.rpc.UpdateDataRequestStatus, func(in *v1.UpdateDataRequestStatusResponse) (port.UpdateDataRequestStatusResponse, error) {
		req, err := grpcin.DecDataRequest(in.GetRequest())
		return port.UpdateDataRequestStatusResponse{Request: req}, err
	})
}

// RequestDataDeletion — порт.
func (c *Client) RequestDataDeletion(ctx context.Context, r port.RequestDataDeletionRequest) (port.RequestDataDeletionResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.RequestDataDeletionRequest) *v1.RequestDataDeletionRequest {
		return &v1.RequestDataDeletionRequest{TenantId: grpcx.IDString(r.TenantID),
			RequestedByUserId: grpcx.IDString(r.RequestedByUserID), ConfirmationPhrase: r.ConfirmationPhrase}
	}, c.rpc.RequestDataDeletion, func(in *v1.RequestDataDeletionResponse) (port.RequestDataDeletionResponse, error) {
		req, created, err := request(in)
		return port.RequestDataDeletionResponse{Request: req, Created: created}, err
	})
}

// PurgeTenantData — порт.
func (c *Client) PurgeTenantData(ctx context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.PurgeTenantDataRequest) *v1.PurgeTenantDataRequest {
		return &v1.PurgeTenantDataRequest{TenantId: grpcx.IDString(r.TenantID), DataRequestId: grpcx.IDString(r.DataRequestID),
			Part: grpcin.PurgeParts.Wire(r.Part)}
	}, c.rpc.PurgeTenantData, func(in *v1.PurgeTenantDataResponse) (port.PurgeTenantDataResponse, error) {
		return port.PurgeTenantDataResponse{DeletedRows: in.GetDeletedRows()}, nil
	})
}

// ReplayDeletion — порт.
func (c *Client) ReplayDeletion(ctx context.Context, r port.ReplayDeletionRequest) (port.ReplayDeletionResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ReplayDeletionRequest) *v1.ReplayDeletionRequest {
		return &v1.ReplayDeletionRequest{TenantId: grpcx.IDString(r.TenantID), RequestId: grpcx.IDString(r.RequestID),
			RequestedAt: grpcx.Timestamp(r.RequestedAt)}
	}, c.rpc.ReplayDeletion, func(in *v1.ReplayDeletionResponse) (port.ReplayDeletionResponse, error) {
		req, created, err := request(in)
		return port.ReplayDeletionResponse{Request: req, Created: created}, err
	})
}

// RequestSubjectExport — порт.
func (c *Client) RequestSubjectExport(ctx context.Context, r port.RequestSubjectRequest) (port.RequestSubjectResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.RequestSubjectRequest) *v1.RequestSubjectExportRequest {
		return &v1.RequestSubjectExportRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID)}
	}, c.rpc.RequestSubjectExport, func(in *v1.RequestSubjectExportResponse) (port.RequestSubjectResponse, error) {
		req, created, err := request(in)
		return port.RequestSubjectResponse{Request: req, Created: created}, err
	})
}

// RequestSubjectDeletion — порт.
func (c *Client) RequestSubjectDeletion(ctx context.Context, r port.RequestSubjectRequest) (port.RequestSubjectResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.RequestSubjectRequest) *v1.RequestSubjectDeletionRequest {
		return &v1.RequestSubjectDeletionRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID)}
	}, c.rpc.RequestSubjectDeletion, func(in *v1.RequestSubjectDeletionResponse) (port.RequestSubjectResponse, error) {
		req, created, err := request(in)
		return port.RequestSubjectResponse{Request: req, Created: created}, err
	})
}
