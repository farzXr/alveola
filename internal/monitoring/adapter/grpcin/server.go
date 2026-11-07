package grpcin

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/grpc"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/monitoringrules/v1"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/grpcx"
)

// Alerts — используемая часть порта (R2.5.3): перечень тревог для сервиса
// агрегации. Остальные методы сервера — UNIMPLEMENTED до выделения
// Monitoring & Rules (R2.5.4).
type Alerts interface {
	ListAlerts(ctx context.Context, req port.ListAlertsRequest) (port.ListAlertsResponse, error)
}

// Server — реализация контракта поверх порта.
type Server struct {
	v1.UnimplementedMonitoringRulesServiceServer

	alerts Alerts
}

// New собирает сервер.
func New(alerts Alerts) *Server { return &Server{alerts: alerts} }

// Register регистрирует сервер в общем gRPC-сервере процесса.
func (s *Server) Register(r grpc.ServiceRegistrar) { v1.RegisterMonitoringRulesServiceServer(r, s) }

// ListAlerts — RPC.
func (s *Server) ListAlerts(ctx context.Context, in *v1.ListAlertsRequest) (*v1.ListAlertsResponse, error) {
	return grpcx.Handle(ctx, in, decListAlerts, func(r port.ListAlertsRequest) uuid.UUID { return r.TenantID },
		s.alerts.ListAlerts, encListAlerts)
}

func decListAlerts(in *v1.ListAlertsRequest) (port.ListAlertsRequest, error) {
	out := port.ListAlertsRequest{States: AlertStates.PortAll(in.GetStates()), Kinds: AlertKinds.PortAll(in.GetKinds()),
		Page:       port.PageRequest{Cursor: in.GetPage().GetCursor(), Limit: in.GetPage().GetLimit()},
		SiteFilter: port.SiteFilter{IncludeUnassigned: in.GetSiteFilter().GetIncludeUnassigned()}}
	if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID}); err != nil {
		return out, err
	}
	for _, s := range in.GetSiteFilter().GetSiteIds() {
		id, err := grpcx.ParseID(s)
		if err != nil {
			return out, err
		}
		out.SiteFilter.SiteIDs = append(out.SiteFilter.SiteIDs, id)
	}
	var err error
	out.Range.From, out.Range.To, err = grpcx.ParseTimeRange(in.GetRange())
	return out, err
}

func encListAlerts(r port.ListAlertsResponse) *v1.ListAlertsResponse {
	out := &v1.AlertPage{Alerts: make([]*v1.Alert, 0, len(r.Alerts)),
		Page: &commonv1.PageResponse{NextCursor: r.Page.NextCursor}}
	for i := range r.Alerts {
		a := &r.Alerts[i]
		out.Alerts = append(out.Alerts, &v1.Alert{AlertId: grpcx.IDString(a.ID), TenantId: grpcx.IDString(a.TenantID),
			DeviceId: grpcx.IDString(a.DeviceID), SiteId: grpcx.IDString(a.SiteID), RuleId: grpcx.IDString(a.RuleID),
			Kind: AlertKinds.Wire(a.Kind), State: AlertStates.Wire(a.State), Severity: Severities.Wire(a.Severity),
			Metric: Metrics.Wire(a.Metric), Value: a.Value, Threshold: a.Threshold, DedupKey: a.DedupKey,
			RepeatIndex: a.RepeatIndex, Seq: a.Seq, Resolution: Resolutions.Wire(a.Resolution),
			TriggeredAt: grpcx.Timestamp(a.TriggeredAt), AcknowledgedAt: grpcx.Timestamp(a.AcknowledgedAt),
			AcknowledgedByUserId: grpcx.IDString(a.AcknowledgedBy), ResolvedAt: grpcx.Timestamp(a.ResolvedAt),
			ResolvedByUserId: grpcx.IDString(a.ResolvedBy), OfflineReason: string(a.OfflineReason),
			ResolutionComment: a.ResolutionComment})
	}
	return &v1.ListAlertsResponse{Result: out}
}

// Перечисления контракта, общие с клиентом (grpcclient).
var (
	AlertStates = grpcx.NewEnum(map[port.AlertState]commonv1.AlertState{
		port.AlertStateFiring:       commonv1.AlertState_ALERT_STATE_FIRING,
		port.AlertStateAcknowledged: commonv1.AlertState_ALERT_STATE_ACKNOWLEDGED,
		port.AlertStateResolved:     commonv1.AlertState_ALERT_STATE_RESOLVED,
	})
	AlertKinds = grpcx.NewEnum(map[port.AlertKind]commonv1.AlertKind{
		port.KindThresholdBreach: commonv1.AlertKind_ALERT_KIND_THRESHOLD_BREACH,
		port.KindDeviceOffline:   commonv1.AlertKind_ALERT_KIND_DEVICE_OFFLINE,
	})
	Resolutions = grpcx.NewEnum(map[port.AlertResolution]commonv1.AlertResolution{
		port.ResolutionRecoveryConfirmed: commonv1.AlertResolution_ALERT_RESOLUTION_RECOVERY_CONFIRMED,
		port.ResolutionManual:            commonv1.AlertResolution_ALERT_RESOLUTION_MANUAL,
		port.ResolutionDeviceOnline:      commonv1.AlertResolution_ALERT_RESOLUTION_DEVICE_ONLINE,
		port.ResolutionDeviceUnbound:     commonv1.AlertResolution_ALERT_RESOLUTION_DEVICE_UNBOUND,
		port.ResolutionRuleDeleted:       commonv1.AlertResolution_ALERT_RESOLUTION_RULE_DELETED,
	})
	Severities = grpcx.NewEnum(map[port.Severity]commonv1.Severity{
		port.RuleSeverityInfo:     commonv1.Severity_SEVERITY_INFO,
		port.RuleSeverityWarning:  commonv1.Severity_SEVERITY_WARNING,
		port.RuleSeverityCritical: commonv1.Severity_SEVERITY_CRITICAL,
	})
	Metrics = grpcx.NewEnum(map[port.Metric]commonv1.Metric{
		port.RuleMetricCO2PPM:       commonv1.Metric_METRIC_CO2_PPM,
		port.RuleMetricTemperatureC: commonv1.Metric_METRIC_TEMPERATURE_C,
		port.RuleMetricHumidityPct:  commonv1.Metric_METRIC_HUMIDITY_PCT,
		port.RuleMetricAQI:          commonv1.Metric_METRIC_AQI,
	})
)
