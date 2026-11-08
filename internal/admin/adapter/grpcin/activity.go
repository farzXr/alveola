package grpcin

import (
	"context"

	"github.com/google/uuid"

	v1 "alveola/gen/alveola/admin/v1"
	"alveola/internal/admin/port"
	"alveola/internal/platform/grpcx"
)

// ---- Журнал организации (port.ActivityLog) ----

// RecordActivity — RPC: потребитель события activity.recorded от имени
// организации записи.
func (s *Server) RecordActivity(ctx context.Context, in *v1.RecordActivityRequest) (*v1.RecordActivityResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.RecordActivityRequest) (port.RecordActivityRequest, error) {
		entry, err := DecActivity(in.GetEntry())
		if err != nil {
			return port.RecordActivityRequest{}, err
		}
		out := port.RecordActivityRequest{Entry: entry}
		err = grpcx.ParseIDs(grpcx.IDField{Value: in.GetEventId(), Into: &out.EventID})
		return out, err
	}, func(r port.RecordActivityRequest) uuid.UUID { return r.Entry.TenantID }, s.d.Activity.RecordActivity,
		func(r port.RecordActivityResponse) *v1.RecordActivityResponse {
			return &v1.RecordActivityResponse{Duplicate: r.Duplicate}
		})
}

// QueryActivityLog — RPC. Поле site_filter порт не принимает
// (port.QueryActivityLogRequest): журнал читает владелец организации.
func (s *Server) QueryActivityLog(ctx context.Context, in *v1.QueryActivityLogRequest) (*v1.QueryActivityLogResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.QueryActivityLogRequest) (port.QueryActivityLogRequest, error) {
		out := port.QueryActivityLogRequest{Actions: ActivityActions.PortAll(in.GetActions()), Page: DecPage(in.GetPage())}
		var err error
		if out.Range, err = DecRange(in.GetRange()); err != nil {
			return out, err
		}
		err = grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetActorUserId(), Into: &out.ActorUserID})
		return out, err
	}, func(r port.QueryActivityLogRequest) uuid.UUID { return r.TenantID }, s.d.Activity.QueryActivityLog,
		func(r port.QueryActivityLogResponse) *v1.QueryActivityLogResponse {
			out := &v1.QueryActivityLogResponse{Entries: make([]*v1.ActivityLogEntry, 0, len(r.Entries)),
				Page: EncPageResponse(r.Page)}
			for _, e := range r.Entries {
				out.Entries = append(out.Entries, EncActivity(e))
			}
			return out
		})
}
