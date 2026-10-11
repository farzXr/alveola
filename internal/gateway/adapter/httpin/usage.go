package httpin

import (
	"context"
	"strings"

	"alveola/api"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// GetUsage — GET /organizations/{orgId}/usage: использование ресурсов
// относительно пределов тарифа (FR-11; US-202; x-required-permission
// organization.view). Предупреждение о приближении к пределу (FR-12) —
// поле warnings: ресурсы, занятые на 80 % и больше (Usage.NearLimit);
// по нему веб-клиент показывает «80 % лимита» (US-202) и «достигнут
// предел» (US-214, exhausted). Предупреждение ничего не блокирует: при
// 100 % отклоняется только добавление нового (429 quota-exceeded).
func (s *Server) GetUsage(ctx context.Context, _ api.GetUsageRequestObject) (api.GetUsageResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermView)
	if err != nil {
		return nil, err
	}
	resp, err := s.tenants.GetUsageReport(ctx, tenantport.GetUsageReportRequest{TenantID: tc.TenantID})
	if err != nil {
		return nil, err
	}
	return api.GetUsage200JSONResponse(usageReport(resp.Usage)), nil
}

// usageReport — отчёт об использовании в типах контракта.
func usageReport(r tenantport.UsageReport) api.UsageReport {
	plan := api.UsageReportPlan(strings.ToLower(string(r.Plan)))
	pending, rules, retention, overridden := int(r.PendingInvitations), int(r.RulesPerDeviceLimit),
		int(r.HistoryRetentionDays), r.LimitsOverridden
	maxRules, totalRules := int(r.MaxRulesOnSingleDevice), int(r.TotalRuleCount)
	out := api.UsageReport{
		Plan:                   &plan,
		DeviceCount:            int(r.Devices.Current),
		DeviceLimit:            int(r.Devices.Limit),
		UserCount:              int(r.Users.Current),
		UserLimit:              int(r.Users.Limit),
		PendingInvitationCount: &pending,
		SiteCount:              int(r.Sites.Current),
		SiteLimit:              int(r.Sites.Limit),
		RulesPerDeviceLimit:    &rules,
		MaxRulesOnSingleDevice: &maxRules,
		TotalRuleCount:         &totalRules,
		HistoryRetentionDays:   &retention,
		LimitsOverridden:       &overridden,
		Warnings:               []api.UsageWarning{},
	}
	for _, u := range []tenantport.Usage{r.Devices, r.Users, r.Sites} {
		if !u.NearLimit() {
			continue
		}
		out.Warnings = append(out.Warnings, api.UsageWarning{
			Resource:    api.UsageWarningResource(u.Resource),
			Current:     int(u.Current),
			Limit:       int(u.Limit),
			Utilization: float32(u.Utilization()),
			Exhausted:   u.Exhausted(),
		})
	}
	return out
}
