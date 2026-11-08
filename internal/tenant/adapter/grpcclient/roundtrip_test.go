package grpcclient_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/adapter/grpcclient"
	"alveola/internal/tenant/adapter/grpcin"
	"alveola/internal/tenant/port"
)

type fake struct {
	members port.ListMembersResponse
	tenant  port.TenantInfo
	limits  port.GetPlanLimitsResponse
	site    port.SiteInfo
	asked   port.ListMembersRequest
	site4   port.GetSiteRequest
	err     error
}

func (f *fake) ListMembers(_ context.Context, r port.ListMembersRequest) (port.ListMembersResponse, error) {
	f.asked = r
	return f.members, f.err
}

func (f *fake) GetTenant(context.Context, port.GetTenantRequest) (port.GetTenantResponse, error) {
	return port.GetTenantResponse{Tenant: f.tenant}, f.err
}

func (f *fake) GetPlanLimits(context.Context, port.GetPlanLimitsRequest) (port.GetPlanLimitsResponse, error) {
	return f.limits, f.err
}

func (f *fake) GetSite(_ context.Context, r port.GetSiteRequest) (port.GetSiteResponse, error) {
	f.site4 = r
	return port.GetSiteResponse{Site: f.site}, f.err
}

func dial(t *testing.T, f *fake) *grpcclient.Client {
	t.Helper()
	cfg := config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}
	s := grpcx.NewServer(cfg, slog.New(slog.DiscardHandler))
	grpcin.New(f).Register(s.Registrar())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	c, closeConn, err := grpcclient.Dial(s.Addr(), cfg)
	require.NoError(t, err)
	t.Cleanup(closeConn)
	return c
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	at := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	f := &fake{
		members: port.ListMembersResponse{NextCursor: "c2", Members: []port.MembershipInfo{{TenantID: id, UserID: uuid.New(),
			Email: "a@b.c", DisplayName: "Анна", Role: port.RoleOperator, Status: port.MemberStatusActive, JoinedAt: at}}},
		tenant: port.TenantInfo{TenantID: id, Name: "Орг", Plan: port.PlanPro, Status: port.StatusPendingPayment,
			CreatedAt: at, TrialEndsAt: at, DeletionScheduledAt: at, StatusReason: "причина"},
		limits: port.GetPlanLimitsResponse{Plan: port.PlanEnterprise, DeviceLimit: 1, RulesPerDeviceLimit: 2, UserLimit: 3,
			SiteLimit: 4, HistoryRetentionDays: 5, AvailableChannels: []port.Channel{port.ChannelEmail, port.ChannelSMS},
			SMSQuotaPerMonth: 6, LimitsOverridden: true, OverrideExpiresAt: at},
		site: port.SiteInfo{SiteID: uuid.New(), TenantID: id, Name: "Корпус 2", Description: "этаж 3", DeviceCount: 7,
			CreatedAt: at, ETag: `"e1"`},
	}
	c := dial(t, f)

	req := port.ListMembersRequest{TenantID: id, Cursor: "c1", Limit: 200}
	got, err := c.ListMembers(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, req, f.asked)
	assert.Equal(t, f.members, got)

	tenant, err := c.GetTenant(t.Context(), port.GetTenantRequest{TenantID: id})
	require.NoError(t, err)
	assert.Equal(t, f.tenant, tenant.Tenant)

	limits, err := c.GetPlanLimits(t.Context(), port.GetPlanLimitsRequest{TenantID: id})
	require.NoError(t, err)
	assert.Equal(t, f.limits, limits)

	site := port.GetSiteRequest{TenantID: id, SiteID: f.site.SiteID}
	gotSite, err := c.GetSite(t.Context(), site)
	require.NoError(t, err)
	assert.Equal(t, site, f.site4)
	assert.Equal(t, f.site, gotSite.Site)
}

func TestRoundTrip_ErrorKind(t *testing.T) {
	t.Parallel()
	c := dial(t, &fake{err: apperr.New(apperr.NotFound, "нет")})
	_, err := c.GetTenant(t.Context(), port.GetTenantRequest{TenantID: uuid.New()})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
}

// Каждое значение перечислений контракта имеет значение порта.
func TestEnums_CoverContract(t *testing.T) {
	t.Parallel()
	for num, name := range commonv1.Plan_name {
		if num != 0 {
			assert.Equal(t, commonv1.Plan(num), grpcin.Plans.Wire(grpcin.Plans.Port(commonv1.Plan(num))), name)
		}
	}
	for num, name := range v1.TenantStatus_name {
		if num != 0 {
			assert.Equal(t, v1.TenantStatus(num), grpcin.Statuses.Wire(grpcin.Statuses.Port(v1.TenantStatus(num))), name)
		}
	}
	for num, name := range commonv1.OrgRole_name {
		if num != 0 {
			assert.Equal(t, commonv1.OrgRole(num), grpcin.Roles.Wire(grpcin.Roles.Port(commonv1.OrgRole(num))), name)
		}
	}
	for num, name := range commonv1.Channel_name {
		if num != 0 {
			assert.Equal(t, commonv1.Channel(num), grpcin.Channels.Wire(grpcin.Channels.Port(commonv1.Channel(num))), name)
		}
	}
	for num, name := range v1.MembershipStatus_name {
		if num != 0 {
			assert.Equal(t, v1.MembershipStatus(num), grpcin.MemberStatuses.Wire(grpcin.MemberStatuses.Port(v1.MembershipStatus(num))), name)
		}
	}
}
