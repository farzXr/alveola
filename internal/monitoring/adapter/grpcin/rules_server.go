package grpcin

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/monitoringrules/v1"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/grpcx"
)

// CreateRule — RPC.
func (s *Server) CreateRule(ctx context.Context, in *v1.CreateRuleRequest) (*v1.CreateRuleResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.CreateRuleRequest) (port.CreateRuleRequest, error) {
		out := port.CreateRuleRequest{Scope: Scopes.Port(in.GetScope()), Metric: Metrics.Port(in.GetMetric()),
			Operator: Operators.Port(in.GetOperator()), Value: in.GetValue(), Severity: Severities.Port(in.GetSeverity())}
		NoiseSettings(in, &out)
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID}, grpcx.IDField{Value: in.GetSiteId(), Into: &out.SiteID},
			grpcx.IDField{Value: in.GetCreatedByUserId(), Into: &out.CreatedByUserID})
		return out, err
	}, func(r port.CreateRuleRequest) uuid.UUID { return r.TenantID }, s.rules.CreateRule,
		func(r port.CreateRuleResponse) *v1.CreateRuleResponse {
			return &v1.CreateRuleResponse{Rule: EncRule(&r.Rule)}
		})
}

// UpdateRule — RPC.
func (s *Server) UpdateRule(ctx context.Context, in *v1.UpdateRuleRequest) (*v1.UpdateRuleResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.UpdateRuleRequest) (port.UpdateRuleRequest, error) {
		out := port.UpdateRuleRequest{UpdateMask: in.GetUpdateMask().GetPaths(), IfMatch: in.GetIfMatch()}
		if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetRuleId(), Into: &out.RuleID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetChangedByUserId(), Into: &out.ChangedByUserID}); err != nil {
			return out, err
		}
		if in.GetRule() != nil {
			r, err := DecRule(in.GetRule())
			if err != nil {
				return out, err
			}
			out.Rule = r
		}
		return out, nil
	}, func(r port.UpdateRuleRequest) uuid.UUID { return r.TenantID }, s.rules.UpdateRule,
		func(r port.UpdateRuleResponse) *v1.UpdateRuleResponse {
			return &v1.UpdateRuleResponse{Rule: EncRule(&r.Rule)}
		})
}

// GetRule — RPC.
func (s *Server) GetRule(ctx context.Context, in *v1.GetRuleRequest) (*v1.GetRuleResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetRuleRequest) (port.GetRuleRequest, error) {
		var out port.GetRuleRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetRuleId(), Into: &out.RuleID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.GetRuleRequest) uuid.UUID { return r.TenantID }, s.rules.GetRule,
		func(r port.GetRuleResponse) *v1.GetRuleResponse { return &v1.GetRuleResponse{Rule: EncRule(&r.Rule)} })
}

// ListRules — RPC.
func (s *Server) ListRules(ctx context.Context, in *v1.ListRulesRequest) (*v1.ListRulesResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.ListRulesRequest) (port.ListRulesRequest, error) {
		out := port.ListRulesRequest{Page: port.PageRequest{Cursor: in.GetPage().GetCursor(), Limit: in.GetPage().GetLimit()},
			IncludeUnassigned: in.GetIncludeUnassigned()}
		if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID}); err != nil {
			return out, err
		}
		for _, id := range in.GetSiteIds() {
			site, err := grpcx.ParseID(id)
			if err != nil {
				return out, err
			}
			out.SiteIDs = append(out.SiteIDs, site)
		}
		return out, nil
	}, func(r port.ListRulesRequest) uuid.UUID { return r.TenantID }, s.rules.ListRules,
		func(r port.ListRulesResponse) *v1.ListRulesResponse {
			out := &v1.ThresholdRuleList{Rules: make([]*v1.ThresholdRule, 0, len(r.Rules)),
				Page: &commonv1.PageResponse{NextCursor: r.Page.NextCursor}}
			for i := range r.Rules {
				out.Rules = append(out.Rules, EncRule(&r.Rules[i]))
			}
			return &v1.ListRulesResponse{Result: out}
		})
}

// DeleteRule — RPC.
func (s *Server) DeleteRule(ctx context.Context, in *v1.DeleteRuleRequest) (*v1.DeleteRuleResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.DeleteRuleRequest) (port.DeleteRuleRequest, error) {
		var out port.DeleteRuleRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetRuleId(), Into: &out.RuleID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDeletedByUserId(), Into: &out.DeletedByUserID})
		return out, err
	}, func(r port.DeleteRuleRequest) uuid.UUID { return r.TenantID }, s.rules.DeleteRule,
		func(r port.DeleteRuleResponse) *v1.DeleteRuleResponse {
			return &v1.DeleteRuleResponse{Deleted: r.Deleted}
		})
}

// CountRules — RPC.
func (s *Server) CountRules(ctx context.Context, in *v1.CountRulesRequest) (*v1.CountRulesResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.CountRulesRequest) (port.CountRulesRequest, error) {
		var out port.CountRulesRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.CountRulesRequest) uuid.UUID { return r.TenantID }, s.rules.CountRules,
		func(r port.CountRulesResponse) *v1.CountRulesResponse {
			return &v1.CountRulesResponse{TotalRuleCount: r.TotalRuleCount, MaxRulesOnSingleDevice: r.MaxRulesOnSingleDevice}
		})
}

// GetAlert — RPC.
func (s *Server) GetAlert(ctx context.Context, in *v1.GetAlertRequest) (*v1.GetAlertResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetAlertRequest) (port.GetAlertRequest, error) {
		var out port.GetAlertRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetAlertId(), Into: &out.AlertID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.GetAlertRequest) uuid.UUID { return r.TenantID }, s.rules.GetAlert,
		func(r port.GetAlertResponse) *v1.GetAlertResponse {
			return &v1.GetAlertResponse{Alert: EncAlert(&r.Alert)}
		})
}

// AcknowledgeAlert — RPC.
func (s *Server) AcknowledgeAlert(ctx context.Context, in *v1.AcknowledgeAlertRequest) (*v1.AcknowledgeAlertResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.AcknowledgeAlertRequest) (port.AcknowledgeAlertRequest, error) {
		var out port.AcknowledgeAlertRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetAlertId(), Into: &out.AlertID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetAcknowledgedByUserId(), Into: &out.AcknowledgedByUserID})
		return out, err
	}, func(r port.AcknowledgeAlertRequest) uuid.UUID { return r.TenantID }, s.rules.AcknowledgeAlert,
		func(r port.AcknowledgeAlertResponse) *v1.AcknowledgeAlertResponse {
			return &v1.AcknowledgeAlertResponse{Alert: EncAlert(&r.Alert)}
		})
}

// ResolveAlert — RPC.
func (s *Server) ResolveAlert(ctx context.Context, in *v1.ResolveAlertRequest) (*v1.ResolveAlertResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.ResolveAlertRequest) (port.ResolveAlertRequest, error) {
		out := port.ResolveAlertRequest{Comment: in.GetComment()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetAlertId(), Into: &out.AlertID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetResolvedByUserId(), Into: &out.ResolvedByUserID})
		return out, err
	}, func(r port.ResolveAlertRequest) uuid.UUID { return r.TenantID }, s.rules.ResolveAlert,
		func(r port.ResolveAlertResponse) *v1.ResolveAlertResponse {
			return &v1.ResolveAlertResponse{Alert: EncAlert(&r.Alert)}
		})
}

// PurgeTenantData — RPC.
func (s *Server) PurgeTenantData(ctx context.Context, in *v1.PurgeTenantDataRequest) (*v1.PurgeTenantDataResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.PurgeTenantDataRequest) (port.PurgeTenantDataRequest, error) {
		var out port.PurgeTenantDataRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDataRequestId(), Into: &out.DataRequestID})
		return out, err
	}, func(r port.PurgeTenantDataRequest) uuid.UUID { return r.TenantID }, s.rules.PurgeTenantData,
		func(r port.PurgeTenantDataResponse) *v1.PurgeTenantDataResponse {
			return &v1.PurgeTenantDataResponse{DeletedRules: r.DeletedRules, DeletedAlerts: r.DeletedAlerts}
		})
}

// EncRule — правило в контракте.
func EncRule(r *port.ThresholdRule) *v1.ThresholdRule {
	forDur, repeat := r.ForDurationSec, r.RepeatIntervalSec
	return &v1.ThresholdRule{RuleId: grpcx.IDString(r.RuleID), TenantId: grpcx.IDString(r.TenantID),
		DeviceId: grpcx.IDString(r.DeviceID), Metric: Metrics.Wire(r.Metric), Operator: Operators.Wire(r.Operator),
		Value: r.Value, Scope: Scopes.Wire(r.Scope), SiteId: grpcx.IDString(r.SiteID),
		EffectiveSiteId: grpcx.IDString(r.EffectiveSiteID), HysteresisValue: r.HysteresisValue,
		ForDurationSec: &forDur, RepeatIntervalSec: &repeat, Severity: Severities.Wire(r.Severity),
		Enabled: r.Enabled, CreatedAt: grpcx.Timestamp(r.CreatedAt), UpdatedAt: grpcx.Timestamp(r.UpdatedAt), Etag: r.ETag}
}

// DecRule — правило в типах порта.
func DecRule(in *v1.ThresholdRule) (port.ThresholdRule, error) {
	out := port.ThresholdRule{Metric: Metrics.Port(in.GetMetric()), Operator: Operators.Port(in.GetOperator()),
		Value: in.GetValue(), Scope: Scopes.Port(in.GetScope()), HysteresisValue: in.HysteresisValue,
		ForDurationSec: in.GetForDurationSec(), RepeatIntervalSec: in.GetRepeatIntervalSec(),
		Severity: Severities.Port(in.GetSeverity()), Enabled: in.GetEnabled(), CreatedAt: grpcx.Time(in.GetCreatedAt()),
		UpdatedAt: grpcx.Time(in.GetUpdatedAt()), ETag: in.GetEtag()}
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetRuleId(), Into: &out.RuleID},
		grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID}, grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID},
		grpcx.IDField{Value: in.GetSiteId(), Into: &out.SiteID},
		grpcx.IDField{Value: in.GetEffectiveSiteId(), Into: &out.EffectiveSiteID})
	return out, err
}

// Mask — пути изменения правила в контракте.
func Mask(paths []string) *fieldmaskpb.FieldMask {
	if paths == nil {
		return nil
	}
	return &fieldmaskpb.FieldMask{Paths: paths}
}
