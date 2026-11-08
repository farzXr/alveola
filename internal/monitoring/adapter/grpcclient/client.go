// Package grpcclient — порт Monitoring & Rules вызовами gRPC: перечень
// тревог для сервиса агрегации (R2.5.3), весь порт для Gateway и
// планировщика монолита, когда модуль выделен (R2.5.4,
// services.monitoring).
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

var _ port.MonitoringRules = (*Client)(nil)

// Client — порт поверх соединения с Monitoring & Rules.
type Client struct {
	rpc v1.MonitoringRulesServiceClient
}

// New — клиент поверх готового соединения.
func New(conn grpc.ClientConnInterface) *Client {
	return &Client{rpc: v1.NewMonitoringRulesServiceClient(conn)}
}

// Dial — соединение и клиент. Повторяются при обрыве только чтения:
// создание правила и смена состояния тревоги — нет.
func Dial(addr string, cfg config.GRPC) (*Client, func(), error) {
	conn, err := grpcx.Dial(addr, cfg, v1.MonitoringRulesService_ServiceDesc.ServiceName,
		"GetRule", "ListRules", "CountRules", "GetAlert", "ListAlerts")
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
		pa, err := grpcin.DecAlert(a)
		if err != nil {
			return out, err
		}
		out.Alerts = append(out.Alerts, pa)
	}
	return out, nil
}
