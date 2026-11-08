// Package grpcclient — порты модуля admin вызовами gRPC
// alveola.admin.v1.PlatformAdminService (R2.5.6): журнал операторов
// (port.PlatformAdmin), журнал организации (port.ActivityLog), состояние
// платформы (port.PlatformHealth) и уничтожение ключей организации
// (port.KeyDestruction). Один клиент на одном соединении реализует все
// четыре: вызывающий объявляет свою узкую зависимость, и этого клиента
// ей достаточно.
package grpcclient

import (
	"context"
	"fmt"

	"google.golang.org/grpc"

	v1 "alveola/gen/alveola/admin/v1"
	"alveola/internal/admin/adapter/grpcin"
	"alveola/internal/admin/port"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

var (
	_ port.PlatformAdmin  = (*Client)(nil)
	_ port.ActivityLog    = (*Client)(nil)
	_ port.PlatformHealth = (*Client)(nil)
	_ port.KeyDestruction = (*Client)(nil)
)

// Client — порты поверх соединения с admin.
type Client struct {
	rpc v1.PlatformAdminServiceClient
}

// New — клиент поверх готового соединения.
func New(conn grpc.ClientConnInterface) *Client {
	return &Client{rpc: v1.NewPlatformAdminServiceClient(conn)}
}

// Dial — соединение с admin и клиент поверх него. Повторяются при обрыве
// чтения (QueryAdminLog, QueryActivityLog, GetPlatformStatus) и записи,
// идемпотентные по построению: завершение операции (повтор — та же
// запись), запись журнала организации (ключ — идентификатор события),
// оповещение (повтор — тот же инцидент) и уничтожение ключей (ключей уже
// нет — пустой ответ). Однофазная запись и начало операции не
// повторяются: второе исполнение — вторая запись журнала.
func Dial(addr string, cfg config.GRPC) (*Client, func(), error) {
	conn, err := grpcx.Dial(addr, cfg, v1.PlatformAdminService_ServiceDesc.ServiceName,
		"QueryAdminLog", "QueryActivityLog", "GetPlatformStatus",
		"CompleteAdminAction", "RecordActivity", "RecordPlatformAlert", "DestroyTenantKeys")
	if err != nil {
		return nil, nil, fmt.Errorf("соединение с admin: %w", err)
	}
	return New(conn), func() {
		_ = conn.Close() //nolint:errcheck // остановка процесса: вызовы завершены, ошибку некому обработать
	}, nil
}

// ---- port.PlatformAdmin ----

// RecordAdminAction — порт.
func (c *Client) RecordAdminAction(ctx context.Context, r port.RecordAdminActionRequest) (port.RecordAdminActionResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.RecordAdminActionRequest) *v1.RecordAdminActionRequest {
		return &v1.RecordAdminActionRequest{TenantId: grpcx.IDString(r.TenantID),
			Actor: grpcin.EncActor(string(r.Actor.Type), r.Actor.ID), Action: grpcin.AdminActions.Wire(r.Action),
			TargetType: r.TargetType, TargetId: r.TargetID, ReasonCode: string(r.ReasonCode),
			Outcome: grpcin.Outcomes.Wire(r.Outcome), AfterState: string(r.AfterState), ReasonDetail: r.ReasonDetail}
	}, c.rpc.RecordAdminAction, func(in *v1.RecordAdminActionResponse) (port.RecordAdminActionResponse, error) {
		var out port.RecordAdminActionResponse
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetAuditId(), Into: &out.AuditID})
		return out, err
	})
}

// BeginAdminAction — порт.
func (c *Client) BeginAdminAction(ctx context.Context, r port.BeginAdminActionRequest) (port.BeginAdminActionResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.BeginAdminActionRequest) *v1.BeginAdminActionRequest {
		return &v1.BeginAdminActionRequest{TenantId: grpcx.IDString(r.TenantID),
			Actor: grpcin.EncActor(string(r.Actor.Type), r.Actor.ID), Action: grpcin.AdminActions.Wire(r.Action),
			TargetType: r.TargetType, TargetId: r.TargetID, ReasonCode: string(r.ReasonCode),
			BeforeState: string(r.BeforeState), ReasonDetail: r.ReasonDetail}
	}, c.rpc.BeginAdminAction, func(in *v1.BeginAdminActionResponse) (port.BeginAdminActionResponse, error) {
		var out port.BeginAdminActionResponse
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetCorrelationId(), Into: &out.CorrelationID})
		return out, err
	})
}

// CompleteAdminAction — порт.
func (c *Client) CompleteAdminAction(ctx context.Context, r port.CompleteAdminActionRequest) (port.CompleteAdminActionResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.CompleteAdminActionRequest) *v1.CompleteAdminActionRequest {
		return &v1.CompleteAdminActionRequest{CorrelationId: grpcx.IDString(r.CorrelationID),
			Outcome: grpcin.Outcomes.Wire(r.Outcome), FailureReason: r.FailureReason, AfterState: string(r.AfterState)}
	}, c.rpc.CompleteAdminAction, func(in *v1.CompleteAdminActionResponse) (port.CompleteAdminActionResponse, error) {
		var out port.CompleteAdminActionResponse
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetAuditId(), Into: &out.AuditID})
		return out, err
	})
}

// QueryAdminLog — порт.
func (c *Client) QueryAdminLog(ctx context.Context, r port.QueryAdminLogRequest) (port.QueryAdminLogResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.QueryAdminLogRequest) *v1.QueryAdminLogRequest {
		return &v1.QueryAdminLogRequest{TenantId: grpcx.IDString(r.TenantID), Actions: grpcin.AdminActions.WireAll(r.Actions),
			ActorId: r.ActorID, Range: grpcin.EncRange(r.Range), Page: grpcin.EncPage(r.Page)}
	}, c.rpc.QueryAdminLog, decQueryAdminLog)
}

func decQueryAdminLog(in *v1.QueryAdminLogResponse) (port.QueryAdminLogResponse, error) {
	out := port.QueryAdminLogResponse{Entries: make([]port.AdminLogEntry, 0, len(in.GetEntries())),
		Page: grpcin.DecPageResponse(in.GetPage())}
	for _, e := range in.GetEntries() {
		pe := port.AdminLogEntry{TenantName: e.GetTenantName(), Actor: grpcin.DecOperatorActor(e.GetActor()),
			Action: grpcin.AdminActions.Port(e.GetAction()), TargetType: e.GetTargetType(), TargetID: e.GetTargetId(),
			ReasonCode: port.ReasonCode(e.GetReasonCode()), Phase: grpcin.Phases.Port(e.GetPhase()),
			Outcome: grpcin.Outcomes.Port(e.GetOutcome()), OccurredAt: grpcx.Time(e.GetOccurredAt())}
		if err := grpcx.ParseIDs(grpcx.IDField{Value: e.GetAuditId(), Into: &pe.AuditID},
			grpcx.IDField{Value: e.GetTenantId(), Into: &pe.TenantID},
			grpcx.IDField{Value: e.GetCorrelationId(), Into: &pe.CorrelationID}); err != nil {
			return out, err
		}
		out.Entries = append(out.Entries, pe)
	}
	return out, nil
}

// ---- port.KeyDestruction ----

// DestroyTenantKeys — порт.
func (c *Client) DestroyTenantKeys(ctx context.Context, r port.DestroyTenantKeysRequest) (port.DestroyTenantKeysResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.DestroyTenantKeysRequest) *v1.DestroyTenantKeysRequest {
		return &v1.DestroyTenantKeysRequest{TenantId: grpcx.IDString(r.TenantID),
			Actor: grpcin.EncActor(string(r.DestroyedBy), r.DestroyedByID), ReasonCode: string(r.Reason),
			DataRequestId: grpcx.IDString(r.DataRequestID)}
	}, c.rpc.DestroyTenantKeys, func(in *v1.DestroyTenantKeysResponse) (port.DestroyTenantKeysResponse, error) {
		out := port.DestroyTenantKeysResponse{DestroyedVersions: in.GetDestroyedVersions()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetAuditId(), Into: &out.AuditID})
		return out, err
	})
}

// ---- port.ActivityLog ----

// RecordActivity — порт.
func (c *Client) RecordActivity(ctx context.Context, r port.RecordActivityRequest) (port.RecordActivityResponse, error) {
	return grpcx.Invoke(ctx, r.Entry.TenantID, r, func(r port.RecordActivityRequest) *v1.RecordActivityRequest {
		return &v1.RecordActivityRequest{EventId: grpcx.IDString(r.EventID), Entry: grpcin.EncActivity(r.Entry)}
	}, c.rpc.RecordActivity, func(in *v1.RecordActivityResponse) (port.RecordActivityResponse, error) {
		return port.RecordActivityResponse{Duplicate: in.GetDuplicate()}, nil
	})
}

// QueryActivityLog — порт.
func (c *Client) QueryActivityLog(ctx context.Context, r port.QueryActivityLogRequest) (port.QueryActivityLogResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.QueryActivityLogRequest) *v1.QueryActivityLogRequest {
		return &v1.QueryActivityLogRequest{TenantId: grpcx.IDString(r.TenantID),
			Actions: grpcin.ActivityActions.WireAll(r.Actions), ActorUserId: grpcx.IDString(r.ActorUserID),
			Range: grpcin.EncRange(r.Range), Page: grpcin.EncPage(r.Page)}
	}, c.rpc.QueryActivityLog, func(in *v1.QueryActivityLogResponse) (port.QueryActivityLogResponse, error) {
		out := port.QueryActivityLogResponse{Entries: make([]port.ActivityLogEntry, 0, len(in.GetEntries())),
			Page: grpcin.DecPageResponse(in.GetPage())}
		for _, e := range in.GetEntries() {
			pe, err := grpcin.DecActivity(e)
			if err != nil {
				return out, err
			}
			out.Entries = append(out.Entries, pe)
		}
		return out, nil
	})
}

// ---- port.PlatformHealth ----

// RecordPlatformAlert — порт.
func (c *Client) RecordPlatformAlert(ctx context.Context, r port.RecordPlatformAlertRequest) (port.RecordPlatformAlertResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.RecordPlatformAlertRequest) *v1.RecordPlatformAlertRequest {
		return &v1.RecordPlatformAlertRequest{AlertName: r.AlertName, Severity: r.Severity, Summary: r.Summary,
			Labels: r.Labels, StartedAt: grpcx.Timestamp(r.StartedAt), ResolvedAt: grpcin.TimestampPtr(r.ResolvedAt)}
	}, c.rpc.RecordPlatformAlert, func(in *v1.RecordPlatformAlertResponse) (port.RecordPlatformAlertResponse, error) {
		var out port.RecordPlatformAlertResponse
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetIncidentId(), Into: &out.IncidentID})
		return out, err
	})
}

// GetPlatformStatus — порт.
func (c *Client) GetPlatformStatus(ctx context.Context, r port.GetPlatformStatusRequest) (port.GetPlatformStatusResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(port.GetPlatformStatusRequest) *v1.GetPlatformStatusRequest {
		return &v1.GetPlatformStatusRequest{}
	}, c.rpc.GetPlatformStatus, decPlatformStatus)
}

func decPlatformStatus(in *v1.GetPlatformStatusResponse) (port.GetPlatformStatusResponse, error) {
	out := port.GetPlatformStatusResponse{State: grpcin.States.Port(in.GetState()), Availability30d: in.GetAvailability_30D(),
		Incidents: make([]port.PlatformIncident, 0, len(in.GetIncidents())), DashboardURL: in.GetDashboardUrl()}
	if m := in.GetMaintenance(); m != nil {
		out.Maintenance = &port.MaintenanceWindow{From: grpcx.Time(m.GetFrom()), To: grpcx.Time(m.GetTo()),
			Description: m.GetDescription(), CriticalDeliveryPreserved: m.GetCriticalDeliveryPreserved()}
	}
	for _, i := range in.GetIncidents() {
		pi := port.PlatformIncident{Severity: port.IncidentSeverity(i.GetSeverity()), Summary: i.GetSummary(),
			StartedAt: grpcx.Time(i.GetStartedAt()), ResolvedAt: grpcin.TimePtr(i.GetResolvedAt())}
		if err := grpcx.ParseIDs(grpcx.IDField{Value: i.GetIncidentId(), Into: &pi.IncidentID}); err != nil {
			return out, err
		}
		out.Incidents = append(out.Incidents, pi)
	}
	return out, nil
}
