// Package grpcclient — часть порта Monitoring & Rules вызовами gRPC
// (R2.5.3): перечень тревог для сервиса агрегации. Полная реализация порта
// — с выделением модуля (R2.5.4).
package grpcclient

import (
	"context"
	"fmt"

	"google.golang.org/grpc"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/monitoringrules/v1"
	"alveola/internal/monitoring/adapter/grpcin"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

var _ grpcin.Alerts = (*Client)(nil)

// Client — часть порта поверх соединения с Monitoring & Rules.
type Client struct {
	rpc v1.MonitoringRulesServiceClient
}

// New — клиент поверх готового соединения.
func New(conn grpc.ClientConnInterface) *Client {
	return &Client{rpc: v1.NewMonitoringRulesServiceClient(conn)}
}

// Dial — соединение и клиент; ListAlerts — чтение и повторяется.
func Dial(addr string, cfg config.GRPC) (*Client, func(), error) {
	conn, err := grpcx.Dial(addr, cfg, v1.MonitoringRulesService_ServiceDesc.ServiceName, "ListAlerts")
	if err != nil {
		return nil, nil, fmt.Errorf("соединение с Monitoring & Rules: %w", err)
	}
	return New(conn), func() {
		_ = conn.Close() //nolint:errcheck // остановка процесса: вызовы завершены, ошибку некому обработать
	}, nil
}

// ListAlerts — порт.
func (c *Client) ListAlerts(ctx context.Context, r port.ListAlertsRequest) (port.ListAlertsResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ListAlertsRequest) *v1.ListAlertsRequest {
		return &v1.ListAlertsRequest{TenantId: grpcx.IDString(r.TenantID), DeviceId: grpcx.IDString(r.DeviceID),
			States: grpcin.AlertStates.WireAll(r.States), Kinds: grpcin.AlertKinds.WireAll(r.Kinds),
			Range: grpcx.TimeRange(r.Range.From, r.Range.To),
			SiteFilter: &commonv1.SiteFilter{SiteIds: grpcx.IDStrings(r.SiteFilter.SiteIDs),
				IncludeUnassigned: r.SiteFilter.IncludeUnassigned},
			Page: &commonv1.PageRequest{Cursor: r.Page.Cursor, Limit: r.Page.Limit}}
	}, c.rpc.ListAlerts, decListAlerts)
}

func decListAlerts(reply *v1.ListAlertsResponse) (port.ListAlertsResponse, error) {
	in := reply.GetResult()
	out := port.ListAlertsResponse{Alerts: make([]port.Alert, 0, len(in.GetAlerts())),
		Page: port.PageResponse{NextCursor: in.GetPage().GetNextCursor()}}
	for _, a := range in.GetAlerts() {
		pa := port.Alert{Kind: grpcin.AlertKinds.Port(a.GetKind()), State: grpcin.AlertStates.Port(a.GetState()),
			Severity: grpcin.Severities.Port(a.GetSeverity()), Metric: grpcin.Metrics.Port(a.GetMetric()),
			Value: a.GetValue(), Threshold: a.GetThreshold(), DedupKey: a.GetDedupKey(), RepeatIndex: a.GetRepeatIndex(),
			Seq: a.GetSeq(), Resolution: grpcin.Resolutions.Port(a.GetResolution()),
			TriggeredAt: grpcx.Time(a.GetTriggeredAt()), AcknowledgedAt: grpcx.Time(a.GetAcknowledgedAt()),
			ResolvedAt: grpcx.Time(a.GetResolvedAt()), OfflineReason: port.OfflineReason(a.GetOfflineReason()),
			ResolutionComment: a.GetResolutionComment()}
		if err := grpcx.ParseIDs(grpcx.IDField{Value: a.GetAlertId(), Into: &pa.ID},
			grpcx.IDField{Value: a.GetTenantId(), Into: &pa.TenantID}, grpcx.IDField{Value: a.GetDeviceId(), Into: &pa.DeviceID},
			grpcx.IDField{Value: a.GetSiteId(), Into: &pa.SiteID}, grpcx.IDField{Value: a.GetRuleId(), Into: &pa.RuleID},
			grpcx.IDField{Value: a.GetAcknowledgedByUserId(), Into: &pa.AcknowledgedBy},
			grpcx.IDField{Value: a.GetResolvedByUserId(), Into: &pa.ResolvedBy}); err != nil {
			return out, err
		}
		out.Alerts = append(out.Alerts, pa)
	}
	return out, nil
}
