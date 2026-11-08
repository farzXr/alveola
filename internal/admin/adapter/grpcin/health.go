package grpcin

import (
	"context"

	v1 "alveola/gen/alveola/admin/v1"
	"alveola/internal/admin/port"
	"alveola/internal/platform/grpcx"
)

// ---- Состояние платформы (port.PlatformHealth) ----

// RecordPlatformAlert — RPC. Без x-tenant-id: вызов от средств
// наблюдаемости.
func (s *Server) RecordPlatformAlert(ctx context.Context, in *v1.RecordPlatformAlertRequest) (*v1.RecordPlatformAlertResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.RecordPlatformAlertRequest) (port.RecordPlatformAlertRequest, error) {
		return port.RecordPlatformAlertRequest{AlertName: in.GetAlertName(), Severity: in.GetSeverity(),
			Summary: in.GetSummary(), Labels: in.GetLabels(), StartedAt: grpcx.Time(in.GetStartedAt()),
			ResolvedAt: TimePtr(in.GetResolvedAt())}, nil
	}, s.d.Health.RecordPlatformAlert, func(r port.RecordPlatformAlertResponse) *v1.RecordPlatformAlertResponse {
		return &v1.RecordPlatformAlertResponse{IncidentId: grpcx.IDString(r.IncidentID)}
	})
}

// GetPlatformStatus — RPC. Без x-tenant-id: сводка одинакова для всех.
func (s *Server) GetPlatformStatus(ctx context.Context, in *v1.GetPlatformStatusRequest) (*v1.GetPlatformStatusResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(*v1.GetPlatformStatusRequest) (port.GetPlatformStatusRequest, error) {
		return port.GetPlatformStatusRequest{}, nil
	}, s.d.Health.GetPlatformStatus, func(r port.GetPlatformStatusResponse) *v1.GetPlatformStatusResponse {
		out := &v1.GetPlatformStatusResponse{State: States.Wire(r.State), Availability_30D: r.Availability30d,
			Incidents: make([]*v1.PlatformIncident, 0, len(r.Incidents)), DashboardUrl: r.DashboardURL}
		if m := r.Maintenance; m != nil {
			out.Maintenance = &v1.MaintenanceWindow{From: grpcx.Timestamp(m.From), To: grpcx.Timestamp(m.To),
				Description: m.Description, CriticalDeliveryPreserved: m.CriticalDeliveryPreserved}
		}
		for _, i := range r.Incidents {
			out.Incidents = append(out.Incidents, &v1.PlatformIncident{IncidentId: grpcx.IDString(i.IncidentID),
				Severity: string(i.Severity), Summary: i.Summary, StartedAt: grpcx.Timestamp(i.StartedAt),
				ResolvedAt: TimestampPtr(i.ResolvedAt)})
		}
		return out
	})
}
