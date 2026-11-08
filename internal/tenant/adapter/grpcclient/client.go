// Package grpcclient — часть порта Tenant вызовами gRPC (R2.5.1): то, что
// нужно выделенным сервисам. Сервис объявляет свою узкую зависимость
// (ListMembers, GetTenant, GetPlanLimits; GetSite — сервису devices,
// R2.5.5), и этого клиента ей достаточно; полная
// реализация порта появится с выделением Tenant (R2.5.6).
package grpcclient

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"google.golang.org/grpc"

	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/adapter/grpcin"
	"alveola/internal/tenant/port"
)

var _ grpcin.Tenants = (*Client)(nil)

// Client — часть порта поверх соединения с Tenant.
type Client struct {
	rpc v1.TenantServiceClient
}

// New — клиент поверх готового соединения.
func New(conn grpc.ClientConnInterface) *Client { return &Client{rpc: v1.NewTenantServiceClient(conn)} }

// Dial — соединение с Tenant и клиент поверх него. Все методы — чтения и
// повторяются при обрыве.
func Dial(addr string, cfg config.GRPC) (*Client, func(), error) {
	conn, err := grpcx.Dial(addr, cfg, v1.TenantService_ServiceDesc.ServiceName, "ListMembers", "GetTenant",
		"GetPlanLimits", "GetSite")
	if err != nil {
		return nil, nil, fmt.Errorf("соединение с Tenant: %w", err)
	}
	return New(conn), func() {
		_ = conn.Close() //nolint:errcheck // остановка процесса: вызовы завершены, ошибку некому обработать
	}, nil
}

// ListMembers — порт.
func (c *Client) ListMembers(ctx context.Context, r port.ListMembersRequest) (port.ListMembersResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ListMembersRequest) *v1.ListMembersRequest {
		return &v1.ListMembersRequest{TenantId: grpcx.IDString(r.TenantID), Cursor: r.Cursor, Limit: r.Limit}
	}, c.rpc.ListMembers, decListMembers)
}

// GetTenant — порт.
func (c *Client) GetTenant(ctx context.Context, r port.GetTenantRequest) (port.GetTenantResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetTenantRequest) *v1.GetTenantRequest {
		return &v1.GetTenantRequest{TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.GetTenant, decGetTenant)
}

// GetPlanLimits — порт.
func (c *Client) GetPlanLimits(ctx context.Context, r port.GetPlanLimitsRequest) (port.GetPlanLimitsResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetPlanLimitsRequest) *v1.GetPlanLimitsRequest {
		return &v1.GetPlanLimitsRequest{TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.GetPlanLimits, func(in *v1.GetPlanLimitsResponse) (port.GetPlanLimitsResponse, error) {
		return port.GetPlanLimitsResponse{Plan: grpcin.Plans.Port(in.GetPlan()), DeviceLimit: in.GetDeviceLimit(),
			RulesPerDeviceLimit: in.GetRulesPerDeviceLimit(), UserLimit: in.GetUserLimit(), SiteLimit: in.GetSiteLimit(),
			HistoryRetentionDays: in.GetHistoryRetentionDays(), AvailableChannels: grpcin.Channels.PortAll(in.GetAvailableChannels()),
			SMSQuotaPerMonth: in.GetSmsQuotaPerMonth(), LimitsOverridden: in.GetLimitsOverridden(),
			OverrideExpiresAt: grpcx.Time(in.GetOverrideExpiresAt())}, nil
	})
}

// GetSite — порт.
func (c *Client) GetSite(ctx context.Context, r port.GetSiteRequest) (port.GetSiteResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetSiteRequest) *v1.GetSiteRequest {
		return &v1.GetSiteRequest{TenantId: grpcx.IDString(r.TenantID), SiteId: grpcx.IDString(r.SiteID)}
	}, c.rpc.GetSite, func(in *v1.GetSiteResponse) (port.GetSiteResponse, error) {
		st := in.GetSite()
		out := port.SiteInfo{Name: st.GetName(), Description: st.GetDescription(), DeviceCount: st.GetDeviceCount(),
			CreatedAt: grpcx.Time(st.GetCreatedAt()), ETag: st.GetEtag()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: st.GetSiteId(), Into: &out.SiteID},
			grpcx.IDField{Value: st.GetTenantId(), Into: &out.TenantID})
		return port.GetSiteResponse{Site: out}, err
	})
}

func decListMembers(in *v1.ListMembersResponse) (port.ListMembersResponse, error) {
	r := in.GetResult()
	out := port.ListMembersResponse{Members: make([]port.MembershipInfo, 0, len(r.GetMembers())), NextCursor: r.GetNextCursor()}
	for _, m := range r.GetMembers() {
		pm := port.MembershipInfo{Email: m.GetEmail(), DisplayName: m.GetDisplayName(), Role: grpcin.Roles.Port(m.GetRole()),
			Status: grpcin.MemberStatuses.Port(m.GetStatus()), JoinedAt: grpcx.Time(m.GetJoinedAt())}
		if err := grpcx.ParseIDs(grpcx.IDField{Value: m.GetTenantId(), Into: &pm.TenantID},
			grpcx.IDField{Value: m.GetUserId(), Into: &pm.UserID}); err != nil {
			return out, err
		}
		out.Members = append(out.Members, pm)
	}
	return out, nil
}

func decGetTenant(in *v1.GetTenantResponse) (port.GetTenantResponse, error) {
	t := in.GetTenant()
	out := port.TenantInfo{Name: t.GetName(), Plan: grpcin.Plans.Port(t.GetPlan()), Status: grpcin.Statuses.Port(t.GetStatus()),
		CreatedAt: grpcx.Time(t.GetCreatedAt()), TrialEndsAt: grpcx.Time(t.GetTrialEndsAt()),
		DeletionScheduledAt: grpcx.Time(t.GetDeletionScheduledAt()), StatusReason: t.GetStatusReason()}
	id, err := uuid.Parse(t.GetTenantId())
	if err != nil {
		return port.GetTenantResponse{}, fmt.Errorf("организация в ответе Tenant: %w", err)
	}
	out.TenantID = id
	return port.GetTenantResponse{Tenant: out}, nil
}
