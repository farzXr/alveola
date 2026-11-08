package grpcclient

import (
	"context"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/monitoringrules/v1"
	"alveola/internal/monitoring/adapter/grpcin"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/grpcx"
)

// CreateRule — порт. Параметры подавления шума — полями с присутствием
// (14–16): ноль у них законен.
func (c *Client) CreateRule(ctx context.Context, r port.CreateRuleRequest) (port.CreateRuleResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.CreateRuleRequest) *v1.CreateRuleRequest {
		return &v1.CreateRuleRequest{TenantId: grpcx.IDString(r.TenantID), DeviceId: grpcx.IDString(r.DeviceID),
			SiteId: grpcx.IDString(r.SiteID), Scope: grpcin.Scopes.Wire(r.Scope), Metric: grpcin.Metrics.Wire(r.Metric),
			Operator: grpcin.Operators.Wire(r.Operator), Value: r.Value, Severity: grpcin.Severities.Wire(r.Severity),
			HysteresisOverride: r.HysteresisValue, ForDurationOverrideSec: r.ForDurationSec,
			RepeatIntervalOverrideSec: r.RepeatIntervalSec, CreatedByUserId: grpcx.IDString(r.CreatedByUserID)}
	}, c.rpc.CreateRule, func(in *v1.CreateRuleResponse) (port.CreateRuleResponse, error) {
		rule, err := grpcin.DecRule(in.GetRule())
		return port.CreateRuleResponse{Rule: rule}, err
	})
}

// UpdateRule — порт.
func (c *Client) UpdateRule(ctx context.Context, r port.UpdateRuleRequest) (port.UpdateRuleResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.UpdateRuleRequest) *v1.UpdateRuleRequest {
		return &v1.UpdateRuleRequest{RuleId: grpcx.IDString(r.RuleID), TenantId: grpcx.IDString(r.TenantID),
			Rule: grpcin.EncRule(&r.Rule), UpdateMask: grpcin.Mask(r.UpdateMask), IfMatch: r.IfMatch,
			ChangedByUserId: grpcx.IDString(r.ChangedByUserID)}
	}, c.rpc.UpdateRule, func(in *v1.UpdateRuleResponse) (port.UpdateRuleResponse, error) {
		rule, err := grpcin.DecRule(in.GetRule())
		return port.UpdateRuleResponse{Rule: rule}, err
	})
}

// GetRule — порт.
func (c *Client) GetRule(ctx context.Context, r port.GetRuleRequest) (port.GetRuleResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetRuleRequest) *v1.GetRuleRequest {
		return &v1.GetRuleRequest{RuleId: grpcx.IDString(r.RuleID), TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.GetRule, func(in *v1.GetRuleResponse) (port.GetRuleResponse, error) {
		rule, err := grpcin.DecRule(in.GetRule())
		return port.GetRuleResponse{Rule: rule}, err
	})
}

// ListRules — порт.
func (c *Client) ListRules(ctx context.Context, r port.ListRulesRequest) (port.ListRulesResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ListRulesRequest) *v1.ListRulesRequest {
		return &v1.ListRulesRequest{TenantId: grpcx.IDString(r.TenantID), DeviceId: grpcx.IDString(r.DeviceID),
			SiteIds: grpcx.IDStrings(r.SiteIDs), IncludeUnassigned: r.IncludeUnassigned,
			Page: &commonv1.PageRequest{Cursor: r.Page.Cursor, Limit: r.Page.Limit}}
	}, c.rpc.ListRules, func(reply *v1.ListRulesResponse) (port.ListRulesResponse, error) {
		in := reply.GetResult()
		out := port.ListRulesResponse{Rules: make([]port.ThresholdRule, 0, len(in.GetRules())),
			Page: port.PageResponse{NextCursor: in.GetPage().GetNextCursor()}}
		for _, w := range in.GetRules() {
			rule, err := grpcin.DecRule(w)
			if err != nil {
				return out, err
			}
			out.Rules = append(out.Rules, rule)
		}
		return out, nil
	})
}

// DeleteRule — порт.
func (c *Client) DeleteRule(ctx context.Context, r port.DeleteRuleRequest) (port.DeleteRuleResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.DeleteRuleRequest) *v1.DeleteRuleRequest {
		return &v1.DeleteRuleRequest{RuleId: grpcx.IDString(r.RuleID), TenantId: grpcx.IDString(r.TenantID),
			DeletedByUserId: grpcx.IDString(r.DeletedByUserID)}
	}, c.rpc.DeleteRule, func(in *v1.DeleteRuleResponse) (port.DeleteRuleResponse, error) {
		return port.DeleteRuleResponse{Deleted: in.GetDeleted()}, nil
	})
}

// CountRules — порт.
func (c *Client) CountRules(ctx context.Context, r port.CountRulesRequest) (port.CountRulesResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.CountRulesRequest) *v1.CountRulesRequest {
		return &v1.CountRulesRequest{TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.CountRules, func(in *v1.CountRulesResponse) (port.CountRulesResponse, error) {
		return port.CountRulesResponse{TotalRuleCount: in.GetTotalRuleCount(),
			MaxRulesOnSingleDevice: in.GetMaxRulesOnSingleDevice()}, nil
	})
}

// GetAlert — порт.
func (c *Client) GetAlert(ctx context.Context, r port.GetAlertRequest) (port.GetAlertResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetAlertRequest) *v1.GetAlertRequest {
		return &v1.GetAlertRequest{AlertId: grpcx.IDString(r.AlertID), TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.GetAlert, func(in *v1.GetAlertResponse) (port.GetAlertResponse, error) {
		a, err := grpcin.DecAlert(in.GetAlert())
		return port.GetAlertResponse{Alert: a}, err
	})
}

// AcknowledgeAlert — порт.
func (c *Client) AcknowledgeAlert(ctx context.Context, r port.AcknowledgeAlertRequest) (port.AcknowledgeAlertResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.AcknowledgeAlertRequest) *v1.AcknowledgeAlertRequest {
		return &v1.AcknowledgeAlertRequest{AlertId: grpcx.IDString(r.AlertID), TenantId: grpcx.IDString(r.TenantID),
			AcknowledgedByUserId: grpcx.IDString(r.AcknowledgedByUserID)}
	}, c.rpc.AcknowledgeAlert, func(in *v1.AcknowledgeAlertResponse) (port.AcknowledgeAlertResponse, error) {
		a, err := grpcin.DecAlert(in.GetAlert())
		return port.AcknowledgeAlertResponse{Alert: a}, err
	})
}

// ResolveAlert — порт.
func (c *Client) ResolveAlert(ctx context.Context, r port.ResolveAlertRequest) (port.ResolveAlertResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ResolveAlertRequest) *v1.ResolveAlertRequest {
		return &v1.ResolveAlertRequest{AlertId: grpcx.IDString(r.AlertID), TenantId: grpcx.IDString(r.TenantID),
			ResolvedByUserId: grpcx.IDString(r.ResolvedByUserID), Comment: r.Comment}
	}, c.rpc.ResolveAlert, func(in *v1.ResolveAlertResponse) (port.ResolveAlertResponse, error) {
		a, err := grpcin.DecAlert(in.GetAlert())
		return port.ResolveAlertResponse{Alert: a}, err
	})
}

// PurgeTenantData — порт.
func (c *Client) PurgeTenantData(ctx context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.PurgeTenantDataRequest) *v1.PurgeTenantDataRequest {
		return &v1.PurgeTenantDataRequest{TenantId: grpcx.IDString(r.TenantID), DataRequestId: grpcx.IDString(r.DataRequestID)}
	}, c.rpc.PurgeTenantData, func(in *v1.PurgeTenantDataResponse) (port.PurgeTenantDataResponse, error) {
		return port.PurgeTenantDataResponse{DeletedRules: in.GetDeletedRules(), DeletedAlerts: in.GetDeletedAlerts()}, nil
	})
}
