package grpcclient_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/adapter/grpcclient"
	"alveola/internal/tenant/adapter/grpcin"
	"alveola/internal/tenant/port"
)

// fake — порт целиком: запоминает запрос и отдаёт заданный ответ
// (R2.5.6: все методы порта проходят контракт без потерь).
type fake struct {
	mu    sync.Mutex
	asked any
	reply any
	err   error
}

var _ port.Tenant = (*fake)(nil)

func (f *fake) set(reply any, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked, f.reply, f.err = nil, reply, err
}

func (f *fake) last() any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked
}

func answer[Resp, Req any](f *fake, r Req) (Resp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = r
	resp, ok := f.reply.(Resp)
	if !ok && f.err == nil {
		return resp, fmt.Errorf("fake: нет ответа %T", resp)
	}
	return resp, f.err
}

func (f *fake) CreateTenant(_ context.Context, r port.CreateTenantRequest) (port.CreateTenantResponse, error) {
	return answer[port.CreateTenantResponse](f, r)
}

func (f *fake) ConfirmOwnerEmail(_ context.Context, r port.ConfirmOwnerEmailRequest) (port.ConfirmOwnerEmailResponse, error) {
	return answer[port.ConfirmOwnerEmailResponse](f, r)
}

func (f *fake) GetEffectiveScope(_ context.Context, r port.GetEffectiveScopeRequest) (port.GetEffectiveScopeResponse, error) {
	return answer[port.GetEffectiveScopeResponse](f, r)
}

func (f *fake) GetTenant(_ context.Context, r port.GetTenantRequest) (port.GetTenantResponse, error) {
	return answer[port.GetTenantResponse](f, r)
}

func (f *fake) ListTenants(_ context.Context, r port.ListTenantsRequest) (port.ListTenantsResponse, error) {
	return answer[port.ListTenantsResponse](f, r)
}

func (f *fake) BlockTenant(_ context.Context, r port.BlockTenantRequest) (port.BlockTenantResponse, error) {
	return answer[port.BlockTenantResponse](f, r)
}

func (f *fake) UnblockTenant(_ context.Context, r port.UnblockTenantRequest) (port.UnblockTenantResponse, error) {
	return answer[port.UnblockTenantResponse](f, r)
}

func (f *fake) GetPlanLimits(_ context.Context, r port.GetPlanLimitsRequest) (port.GetPlanLimitsResponse, error) {
	return answer[port.GetPlanLimitsResponse](f, r)
}

func (f *fake) InviteUser(_ context.Context, r port.InviteUserRequest) (port.InviteUserResponse, error) {
	return answer[port.InviteUserResponse](f, r)
}

func (f *fake) AcceptInvitation(_ context.Context, r port.AcceptInvitationRequest) (port.AcceptInvitationResponse, error) {
	return answer[port.AcceptInvitationResponse](f, r)
}

func (f *fake) RevokeInvitation(_ context.Context, r port.RevokeInvitationRequest) (port.RevokeInvitationResponse, error) {
	return answer[port.RevokeInvitationResponse](f, r)
}

func (f *fake) ListInvitations(_ context.Context, r port.ListInvitationsRequest) (port.ListInvitationsResponse, error) {
	return answer[port.ListInvitationsResponse](f, r)
}

func (f *fake) ListMembers(_ context.Context, r port.ListMembersRequest) (port.ListMembersResponse, error) {
	return answer[port.ListMembersResponse](f, r)
}

func (f *fake) AssignRole(_ context.Context, r port.AssignRoleRequest) (port.AssignRoleResponse, error) {
	return answer[port.AssignRoleResponse](f, r)
}

func (f *fake) RemoveMember(_ context.Context, r port.RemoveMemberRequest) (port.RemoveMemberResponse, error) {
	return answer[port.RemoveMemberResponse](f, r)
}

func (f *fake) GetSubscription(_ context.Context, r port.GetSubscriptionRequest) (port.GetSubscriptionResponse, error) {
	return answer[port.GetSubscriptionResponse](f, r)
}

func (f *fake) GetUsageReport(_ context.Context, r port.GetUsageReportRequest) (port.GetUsageReportResponse, error) {
	return answer[port.GetUsageReportResponse](f, r)
}

func (f *fake) CreateSite(_ context.Context, r port.CreateSiteRequest) (port.CreateSiteResponse, error) {
	return answer[port.CreateSiteResponse](f, r)
}

func (f *fake) RenameSite(_ context.Context, r port.RenameSiteRequest) (port.RenameSiteResponse, error) {
	return answer[port.RenameSiteResponse](f, r)
}

func (f *fake) ListSites(_ context.Context, r port.ListSitesRequest) (port.ListSitesResponse, error) {
	return answer[port.ListSitesResponse](f, r)
}

func (f *fake) GetSite(_ context.Context, r port.GetSiteRequest) (port.GetSiteResponse, error) {
	return answer[port.GetSiteResponse](f, r)
}

func (f *fake) DeleteSite(_ context.Context, r port.DeleteSiteRequest) (port.DeleteSiteResponse, error) {
	return answer[port.DeleteSiteResponse](f, r)
}

func (f *fake) GrantSiteRole(_ context.Context, r port.GrantSiteRoleRequest) (port.GrantSiteRoleResponse, error) {
	return answer[port.GrantSiteRoleResponse](f, r)
}

func (f *fake) RevokeSiteRole(_ context.Context, r port.RevokeSiteRoleRequest) (port.RevokeSiteRoleResponse, error) {
	return answer[port.RevokeSiteRoleResponse](f, r)
}

func (f *fake) ListSiteRoles(_ context.Context, r port.ListSiteRolesRequest) (port.ListSiteRolesResponse, error) {
	return answer[port.ListSiteRolesResponse](f, r)
}

func (f *fake) RequestDataExport(_ context.Context, r port.RequestDataExportRequest) (port.RequestDataExportResponse, error) {
	return answer[port.RequestDataExportResponse](f, r)
}

func (f *fake) GetDataRequest(_ context.Context, r port.GetDataRequestRequest) (port.GetDataRequestResponse, error) {
	return answer[port.GetDataRequestResponse](f, r)
}

func (f *fake) ListDataRequests(_ context.Context, r port.ListDataRequestsRequest) (port.ListDataRequestsResponse, error) {
	return answer[port.ListDataRequestsResponse](f, r)
}

func (f *fake) UpdateDataRequestStatus(_ context.Context, r port.UpdateDataRequestStatusRequest) (port.UpdateDataRequestStatusResponse, error) {
	return answer[port.UpdateDataRequestStatusResponse](f, r)
}

func (f *fake) RequestDataDeletion(_ context.Context, r port.RequestDataDeletionRequest) (port.RequestDataDeletionResponse, error) {
	return answer[port.RequestDataDeletionResponse](f, r)
}

func (f *fake) PurgeTenantData(_ context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	return answer[port.PurgeTenantDataResponse](f, r)
}

func (f *fake) ReplayDeletion(_ context.Context, r port.ReplayDeletionRequest) (port.ReplayDeletionResponse, error) {
	return answer[port.ReplayDeletionResponse](f, r)
}

func (f *fake) RequestSubjectExport(_ context.Context, r port.RequestSubjectRequest) (port.RequestSubjectResponse, error) {
	return answer[port.RequestSubjectResponse](f, r)
}

func (f *fake) RequestSubjectDeletion(_ context.Context, r port.RequestSubjectRequest) (port.RequestSubjectResponse, error) {
	return answer[port.RequestSubjectResponse](f, r)
}

var testGRPC = config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}

// serve — сервер процесса, как у выделенного Tenant: методы без
// организации — без x-tenant-id.
func serve(t *testing.T, f *fake) string {
	t.Helper()
	s := grpcx.NewServer(testGRPC, slog.New(slog.DiscardHandler), grpcx.WithoutTenant(grpcin.SystemMethods...))
	grpcin.New(f).Register(s.Registrar())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	return s.Addr()
}

func dial(t *testing.T, f *fake) *grpcclient.Client {
	t.Helper()
	c, closeConn, err := grpcclient.Dial(serve(t, f), testGRPC)
	require.NoError(t, err)
	t.Cleanup(closeConn)
	return c
}

// raw — контракт без клиента порта: вызовы в обход его правил
// (заголовок, тело), ошибки — видом apperr.
func raw(t *testing.T, addr string) v1.TenantServiceClient {
	t.Helper()
	conn, err := grpcx.Dial(addr, testGRPC, v1.TenantService_ServiceDesc.ServiceName)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // конец теста
	return v1.NewTenantServiceClient(conn)
}

type rpcCase struct {
	name       string
	req, reply any
	call       func(context.Context, *grpcclient.Client) (any, error)
}

func rc[Req, Resp any](name string, req Req, reply Resp,
	m func(*grpcclient.Client, context.Context, Req) (Resp, error)) rpcCase {
	return rpcCase{name: name, req: req, reply: reply, call: func(ctx context.Context, c *grpcclient.Client) (any, error) {
		return m(c, ctx, req)
	}}
}

// Каждый метод порта: запрос и ответ со всеми полями проходят сервер и
// клиент без потерь.
func TestRoundTrip(t *testing.T) {
	t.Parallel()
	tenant, user, other, site := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 11, 8, 10, 0, 0, 0, time.UTC)
	later := at.Add(72 * time.Hour)
	org := port.TenantInfo{TenantID: tenant, Name: "Гимназия 1", Plan: port.PlanPro, Status: port.StatusBlockedAdmin,
		CreatedAt: at, TrialEndsAt: later, DeletionScheduledAt: later, StatusReason: "нарушение условий"}
	member := port.MembershipInfo{TenantID: tenant, UserID: user, Email: "anna@example.org", DisplayName: "Анна",
		Role: port.RoleOperator, Status: port.MemberStatusActive, JoinedAt: at}
	invitation := port.InvitationInfo{InvitationID: uuid.New(), TenantID: tenant, Email: "boris@example.org",
		Role: port.RoleViewer, Status: port.InvitationAccepted, ExpiresAt: later, AcceptedAt: at}
	place := port.SiteInfo{SiteID: site, TenantID: tenant, Name: "Корпус 2", Description: "этаж 3", DeviceCount: 7,
		CreatedAt: at, ETag: `"e1"`}
	grant := port.SiteRoleGrantInfo{GrantID: uuid.New(), TenantID: tenant, UserID: user, SiteID: site,
		Role: port.SiteRoleOperator, GrantedByUserID: other, GrantedAt: at, Email: "anna@example.org"}
	done := at.Add(time.Hour)
	steps := []port.DeletionStep{
		{Owner: "devices", Status: port.DeletionStepDone, Attempts: 2, CompletedAt: &done},
		{Owner: "telemetry", Status: port.DeletionStepFailed, Attempts: 5, FailureReason: "таймаут"},
	}
	request := port.DataRequestInfo{RequestID: uuid.New(), TenantID: tenant, Kind: port.DataRequestDeletion,
		Status: port.DataRequestFailed, ExportURI: "s3://exports/a.zip", ExportExpiresAt: later, RequestedAt: at,
		DueAt: later, CompletedAt: done, RequestedByUserID: user, FailureReason: "шаг telemetry", Steps: steps,
		SubjectUserID: other}
	description := ""
	page := port.PageRequest{Cursor: "c1", Limit: 200}
	next := port.PageResponse{NextCursor: "c2"}

	cases := []rpcCase{
		rc("CreateTenant", port.CreateTenantRequest{Name: "Гимназия 1", Plan: port.PlanTrial, OwnerEmail: "anna@example.org",
			OwnerUserID: user, OwnerDisplayName: "Анна"}, port.CreateTenantResponse{Tenant: org}, (*grpcclient.Client).CreateTenant),
		rc("ConfirmOwnerEmail", port.ConfirmOwnerEmailRequest{TenantID: tenant, UserID: user},
			port.ConfirmOwnerEmailResponse{Tenant: org, Confirmed: true}, (*grpcclient.Client).ConfirmOwnerEmail),
		rc("GetEffectiveScope", port.GetEffectiveScopeRequest{TenantID: tenant, UserID: user},
			port.GetEffectiveScopeResponse{Scope: port.EffectiveScope{TenantID: tenant, UserID: user, OrgRole: port.RoleAdmin,
				SiteGrants: []port.SiteRoleGrantInfo{grant}, OrgWide: true}}, (*grpcclient.Client).GetEffectiveScope),
		rc("GetTenant", port.GetTenantRequest{TenantID: tenant}, port.GetTenantResponse{Tenant: org},
			(*grpcclient.Client).GetTenant),
		rc("ListTenants", port.ListTenantsRequest{SupportOperatorID: "op-7",
			Statuses: []port.Status{port.StatusTrial, port.StatusBlockedAdmin}, Query: "гимн", Cursor: "c1", Limit: 20},
			port.ListTenantsResponse{Result: port.TenantPage{Tenants: []port.TenantInfo{org}, NextCursor: "c2"}},
			(*grpcclient.Client).ListTenants),
		rc("BlockTenant", port.BlockTenantRequest{TenantID: tenant, Reason: "спам", SupportOperatorID: "op-7"},
			port.BlockTenantResponse{Tenant: org}, (*grpcclient.Client).BlockTenant),
		rc("UnblockTenant", port.UnblockTenantRequest{TenantID: tenant, Reason: "устранено", SupportOperatorID: "op-7"},
			port.UnblockTenantResponse{Tenant: org}, (*grpcclient.Client).UnblockTenant),
		rc("GetPlanLimits", port.GetPlanLimitsRequest{TenantID: tenant}, port.GetPlanLimitsResponse{Plan: port.PlanEnterprise,
			DeviceLimit: 1, RulesPerDeviceLimit: 2, UserLimit: 3, SiteLimit: 4, HistoryRetentionDays: 5,
			AvailableChannels: []port.Channel{port.ChannelEmail, port.ChannelPush, port.ChannelSMS}, SMSQuotaPerMonth: 6,
			LimitsOverridden: true, OverrideExpiresAt: later}, (*grpcclient.Client).GetPlanLimits),
		rc("InviteUser", port.InviteUserRequest{TenantID: tenant, Email: "boris@example.org", Role: port.RoleViewer,
			InvitedByUserID: user}, port.InviteUserResponse{Invitation: invitation}, (*grpcclient.Client).InviteUser),
		rc("AcceptInvitation", port.AcceptInvitationRequest{InvitationToken: "link-1", IdpSubjectID: user.String(),
			Email: "anna@example.org", DisplayName: "Анна", AccountTenantID: tenant},
			port.AcceptInvitationResponse{Membership: member}, (*grpcclient.Client).AcceptInvitation),
		rc("RevokeInvitation", port.RevokeInvitationRequest{InvitationID: invitation.InvitationID, TenantID: tenant,
			RevokedByUserID: user}, port.RevokeInvitationResponse{Revoked: true}, (*grpcclient.Client).RevokeInvitation),
		rc("ListInvitations", port.ListInvitationsRequest{TenantID: tenant,
			Statuses: []port.InvitationStatus{port.InvitationPending, port.InvitationExpired, port.InvitationRevoked}, Page: page},
			port.ListInvitationsResponse{Invitations: []port.InvitationInfo{invitation}, Page: next},
			(*grpcclient.Client).ListInvitations),
		rc("ListMembers", port.ListMembersRequest{TenantID: tenant, Cursor: "c1", Limit: 200},
			port.ListMembersResponse{Members: []port.MembershipInfo{member}, NextCursor: "c2"}, (*grpcclient.Client).ListMembers),
		rc("AssignRole", port.AssignRoleRequest{TenantID: tenant, UserID: user, Role: port.RoleOwner, ChangedByUserID: other},
			port.AssignRoleResponse{Membership: member}, (*grpcclient.Client).AssignRole),
		rc("RemoveMember", port.RemoveMemberRequest{TenantID: tenant, UserID: user, RemovedByUserID: other},
			port.RemoveMemberResponse{Removed: true}, (*grpcclient.Client).RemoveMember),
		rc("GetSubscription", port.GetSubscriptionRequest{TenantID: tenant},
			port.GetSubscriptionResponse{Subscription: port.SubscriptionInfo{SubscriptionID: tenant, TenantID: tenant,
				Plan: port.PlanBasic, Status: port.SubscriptionPendingPayment, PeriodStart: at, PeriodEnd: later}},
			(*grpcclient.Client).GetSubscription),
		rc("GetUsageReport", port.GetUsageReportRequest{TenantID: tenant},
			port.GetUsageReportResponse{Usage: port.UsageReport{TenantID: tenant, Plan: port.PlanPro,
				Devices:             port.Usage{Resource: port.QuotaDevices, Current: 8, Limit: 10, Overridden: true},
				Users:               port.Usage{Resource: port.QuotaUsers, Current: 4, Limit: 5},
				PendingInvitations:  1,
				Sites:               port.Usage{Resource: port.QuotaSites, Current: 2, Limit: 3, Overridden: true},
				RulesPerDeviceLimit: 20, MaxRulesOnSingleDevice: 9, TotalRuleCount: 31, HistoryRetentionDays: 365,
				LimitsOverridden: true}}, (*grpcclient.Client).GetUsageReport),
		rc("CreateSite", port.CreateSiteRequest{TenantID: tenant, Name: "Корпус 2", Description: "этаж 3", CreatedByUserID: user},
			port.CreateSiteResponse{Site: place}, (*grpcclient.Client).CreateSite),
		rc("RenameSite", port.RenameSiteRequest{TenantID: tenant, SiteID: site, Name: "Корпус 3", Description: &description,
			ChangedByUserID: user, IfMatch: `"e1"`}, port.RenameSiteResponse{Site: place}, (*grpcclient.Client).RenameSite),
		rc("RenameSite без описания", port.RenameSiteRequest{TenantID: tenant, SiteID: site, Name: "Корпус 3",
			ChangedByUserID: user, IfMatch: `"e1"`}, port.RenameSiteResponse{Site: place}, (*grpcclient.Client).RenameSite),
		rc("ListSites", port.ListSitesRequest{TenantID: tenant, Page: page, SiteIDs: []uuid.UUID{site, other}},
			port.ListSitesResponse{Sites: []port.SiteInfo{place}, Page: next}, (*grpcclient.Client).ListSites),
		rc("ListSites все", port.ListSitesRequest{TenantID: tenant, Page: page},
			port.ListSitesResponse{Sites: []port.SiteInfo{place}, Page: next}, (*grpcclient.Client).ListSites),
		rc("ListSites пустая область", port.ListSitesRequest{TenantID: tenant, Page: page, SiteIDs: []uuid.UUID{}},
			port.ListSitesResponse{Sites: []port.SiteInfo{}}, (*grpcclient.Client).ListSites),
		rc("GetSite", port.GetSiteRequest{TenantID: tenant, SiteID: site}, port.GetSiteResponse{Site: place},
			(*grpcclient.Client).GetSite),
		rc("DeleteSite", port.DeleteSiteRequest{TenantID: tenant, SiteID: site, DeletedByUserID: user},
			port.DeleteSiteResponse{Deleted: true}, (*grpcclient.Client).DeleteSite),
		rc("GrantSiteRole", port.GrantSiteRoleRequest{TenantID: tenant, UserID: user, SiteID: site, Role: port.SiteRoleAdmin,
			GrantedByUserID: other}, port.GrantSiteRoleResponse{Grant: grant}, (*grpcclient.Client).GrantSiteRole),
		rc("RevokeSiteRole", port.RevokeSiteRoleRequest{TenantID: tenant, UserID: user, SiteID: site, RevokedByUserID: other},
			port.RevokeSiteRoleResponse{Revoked: true}, (*grpcclient.Client).RevokeSiteRole),
		rc("ListSiteRoles", port.ListSiteRolesRequest{TenantID: tenant, UserID: user, SiteID: site, Page: page},
			port.ListSiteRolesResponse{Grants: []port.SiteRoleGrantInfo{grant}, Page: next}, (*grpcclient.Client).ListSiteRoles),
		rc("RequestDataExport", port.RequestDataExportRequest{TenantID: tenant, RequestedByUserID: user},
			port.RequestDataExportResponse{Request: request, Created: true}, (*grpcclient.Client).RequestDataExport),
		rc("GetDataRequest", port.GetDataRequestRequest{RequestID: request.RequestID, TenantID: tenant},
			port.GetDataRequestResponse{Request: request}, (*grpcclient.Client).GetDataRequest),
		rc("ListDataRequests", port.ListDataRequestsRequest{TenantID: tenant,
			Statuses: []port.DataRequestStatus{port.DataRequestPending, port.DataRequestReady}, Page: page},
			port.ListDataRequestsResponse{Requests: []port.DataRequestInfo{request}, Page: next},
			(*grpcclient.Client).ListDataRequests),
		rc("ListDataRequests всех организаций", port.ListDataRequestsRequest{
			Statuses: []port.DataRequestStatus{port.DataRequestInProgress, port.DataRequestCompleted}, Page: page},
			port.ListDataRequestsResponse{Requests: []port.DataRequestInfo{request}, Page: next},
			(*grpcclient.Client).ListDataRequests),
		rc("UpdateDataRequestStatus", port.UpdateDataRequestStatusRequest{TenantID: tenant, RequestID: request.RequestID,
			Status: port.DataRequestReady, ExportURI: "s3://exports/a.zip", ExportExpiresAt: later, FailureReason: "нет",
			Steps: steps}, port.UpdateDataRequestStatusResponse{Request: request}, (*grpcclient.Client).UpdateDataRequestStatus),
		rc("UpdateDataRequestStatus без шагов", port.UpdateDataRequestStatusRequest{TenantID: tenant,
			RequestID: request.RequestID, Status: port.DataRequestInProgress},
			port.UpdateDataRequestStatusResponse{Request: port.DataRequestInfo{RequestID: request.RequestID, TenantID: tenant,
				Kind: port.DataRequestExport, Status: port.DataRequestInProgress, RequestedAt: at, DueAt: later}},
			(*grpcclient.Client).UpdateDataRequestStatus),
		rc("RequestDataDeletion", port.RequestDataDeletionRequest{TenantID: tenant, RequestedByUserID: user,
			ConfirmationPhrase: "Гимназия 1"}, port.RequestDataDeletionResponse{Request: request, Created: true},
			(*grpcclient.Client).RequestDataDeletion),
		rc("PurgeTenantData", port.PurgeTenantDataRequest{TenantID: tenant, DataRequestID: request.RequestID,
			Part: port.PurgeOrganization}, port.PurgeTenantDataResponse{DeletedRows: 42}, (*grpcclient.Client).PurgeTenantData),
		rc("ReplayDeletion", port.ReplayDeletionRequest{TenantID: tenant, RequestID: request.RequestID, RequestedAt: at},
			port.ReplayDeletionResponse{Request: request, Created: true}, (*grpcclient.Client).ReplayDeletion),
		rc("RequestSubjectExport", port.RequestSubjectRequest{TenantID: tenant, UserID: user},
			port.RequestSubjectResponse{Request: request, Created: true}, (*grpcclient.Client).RequestSubjectExport),
		rc("RequestSubjectDeletion", port.RequestSubjectRequest{TenantID: tenant, UserID: user},
			port.RequestSubjectResponse{Request: request}, (*grpcclient.Client).RequestSubjectDeletion),
	}
	f := &fake{}
	c := dial(t, f)
	for _, tc := range cases {
		f.set(tc.reply, nil)
		got, err := tc.call(t.Context(), c)
		require.NoError(t, err, tc.name)
		// cmp различает nil и пустой перечень: пустая область площадок и
		// «шаги не меняются» — разные запросы.
		if d := cmp.Diff(tc.req, f.last()); d != "" {
			t.Errorf("%s: запрос (-ожидалось +пришло):\n%s", tc.name, d)
		}
		if d := cmp.Diff(tc.reply, got); d != "" {
			t.Errorf("%s: ответ (-ожидалось +пришло):\n%s", tc.name, d)
		}
	}
}

// Ошибка порта доходит видом и полями, как при вызове в процессе.
func TestRoundTrip_ErrorKind(t *testing.T) {
	t.Parallel()
	f := &fake{}
	c := dial(t, f)

	f.set(nil, apperr.New(apperr.NotFound, "нет"))
	_, err := c.GetTenant(t.Context(), port.GetTenantRequest{TenantID: uuid.New()})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))

	refs := []apperr.Reference{{Type: "DEVICE", ID: uuid.NewString()}}
	f.set(nil, &apperr.Error{Kind: apperr.Conflict, Err: errors.New("площадка не пуста"), References: refs})
	_, err = c.DeleteSite(t.Context(), port.DeleteSiteRequest{TenantID: uuid.New(), SiteID: uuid.New()})
	assert.Equal(t, apperr.Conflict, apperr.KindOf(err))
	got, ok := apperr.ReferencesOf(err)
	require.True(t, ok)
	assert.Equal(t, refs, got)

	// Не UUID в теле — BadRequest до вызова порта.
	f.set(nil, nil)
	tenant := uuid.New()
	_, err = raw(t, serve(t, f)).GetSite(grpcx.WithTenant(t.Context(), tenant),
		&v1.GetSiteRequest{TenantId: tenant.String(), SiteId: "not-a-uuid"})
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err))
	assert.Nil(t, f.last())
}

// Организация заголовка обязана совпасть с организацией тела; методы
// организации без заголовка не вызываются, служебные — вызываются.
func TestTenantHeader(t *testing.T) {
	t.Parallel()
	f := &fake{}
	rpc := raw(t, serve(t, f))
	a, b := uuid.New(), uuid.New()
	ctxA := grpcx.WithTenant(t.Context(), a)

	_, err := rpc.GetSite(ctxA, &v1.GetSiteRequest{TenantId: b.String(), SiteId: uuid.NewString()})
	assert.Equal(t, apperr.Forbidden, apperr.KindOf(err), "чужая организация в теле")
	_, err = rpc.GetTenant(t.Context(), &v1.GetTenantRequest{TenantId: a.String()})
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err), "без заголовка")

	_, err = rpc.ListDataRequests(ctxA, &v1.ListDataRequestsRequest{TenantId: b.String()})
	assert.Equal(t, apperr.Forbidden, apperr.KindOf(err), "перечень заявок чужой организации")
	_, err = rpc.ListDataRequests(t.Context(), &v1.ListDataRequestsRequest{TenantId: a.String()})
	assert.Equal(t, apperr.Forbidden, apperr.KindOf(err), "перечень заявок организации без заголовка")
	_, err = rpc.ListDataRequests(ctxA, &v1.ListDataRequestsRequest{})
	assert.Equal(t, apperr.Forbidden, apperr.KindOf(err), "перебор всех организаций от имени одной")
	assert.Nil(t, f.last(), "порт не вызывался")

	f.set(port.ListDataRequestsResponse{}, nil)
	_, err = rpc.ListDataRequests(ctxA, &v1.ListDataRequestsRequest{TenantId: a.String()})
	require.NoError(t, err)
	_, err = rpc.ListDataRequests(t.Context(), &v1.ListDataRequestsRequest{})
	require.NoError(t, err)
	f.set(port.ListTenantsResponse{}, nil)
	_, err = rpc.ListTenants(t.Context(), &v1.ListTenantsRequest{SupportOperatorId: "op-7"})
	require.NoError(t, err)
}

// for_user_id модуль не разрешает: запрос с ним отвергается, а не
// возвращает все площадки организации.
func TestListSites_ForUserRejected(t *testing.T) {
	t.Parallel()
	f := &fake{}
	tenant := uuid.New()
	_, err := raw(t, serve(t, f)).ListSites(grpcx.WithTenant(t.Context(), tenant),
		&v1.ListSitesRequest{TenantId: tenant.String(), ForUserId: uuid.NewString()})
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err))
	assert.Nil(t, f.last())
}

// Устаревшие проверки квот объявлены и отвечают UNIMPLEMENTED (решение
// R2.5.6).
func TestDeprecatedQuotaChecks_Unimplemented(t *testing.T) {
	t.Parallel()
	conn, err := grpc.NewClient(serve(t, &fake{}), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // конец теста
	rpc := v1.NewTenantServiceClient(conn)
	tenant := uuid.New()
	ctx := grpcx.WithTenant(t.Context(), tenant)
	_, err = rpc.CheckDeviceQuota(ctx, &v1.CheckDeviceQuotaRequest{TenantId: tenant.String()})
	assert.Equal(t, codes.Unimplemented, status.Code(err))
	_, err = rpc.CheckUserQuota(ctx, &v1.CheckUserQuotaRequest{TenantId: tenant.String()})
	assert.Equal(t, codes.Unimplemented, status.Code(err))
	_, err = rpc.CheckRuleQuota(ctx, &v1.CheckRuleQuotaRequest{TenantId: tenant.String()})
	assert.Equal(t, codes.Unimplemented, status.Code(err))
}

// Каждое значение перечислений контракта имеет значение порта.
func TestEnums_CoverContract(t *testing.T) {
	t.Parallel()
	cover := func(names map[int32]string, roundTrip func(int32) int32) {
		for num, name := range names {
			if num != 0 {
				assert.Equal(t, num, roundTrip(num), name)
			}
		}
	}
	cover(commonv1.Plan_name, func(n int32) int32 { return int32(grpcin.Plans.Wire(grpcin.Plans.Port(commonv1.Plan(n)))) })
	cover(v1.TenantStatus_name, func(n int32) int32 {
		return int32(grpcin.Statuses.Wire(grpcin.Statuses.Port(v1.TenantStatus(n))))
	})
	cover(commonv1.OrgRole_name, func(n int32) int32 { return int32(grpcin.Roles.Wire(grpcin.Roles.Port(commonv1.OrgRole(n)))) })
	cover(commonv1.SiteRole_name, func(n int32) int32 {
		return int32(grpcin.SiteRoles.Wire(grpcin.SiteRoles.Port(commonv1.SiteRole(n))))
	})
	cover(commonv1.Channel_name, func(n int32) int32 {
		return int32(grpcin.Channels.Wire(grpcin.Channels.Port(commonv1.Channel(n))))
	})
	cover(v1.MembershipStatus_name, func(n int32) int32 {
		return int32(grpcin.MemberStatuses.Wire(grpcin.MemberStatuses.Port(v1.MembershipStatus(n))))
	})
	cover(v1.InvitationStatus_name, func(n int32) int32 {
		return int32(grpcin.InvitationStatuses.Wire(grpcin.InvitationStatuses.Port(v1.InvitationStatus(n))))
	})
	cover(v1.SubscriptionStatus_name, func(n int32) int32 {
		return int32(grpcin.SubscriptionStatuses.Wire(grpcin.SubscriptionStatuses.Port(v1.SubscriptionStatus(n))))
	})
	cover(v1.DataRequestKind_name, func(n int32) int32 {
		return int32(grpcin.DataRequestKinds.Wire(grpcin.DataRequestKinds.Port(v1.DataRequestKind(n))))
	})
	cover(v1.DataRequestStatus_name, func(n int32) int32 {
		return int32(grpcin.DataRequestStatuses.Wire(grpcin.DataRequestStatuses.Port(v1.DataRequestStatus(n))))
	})
	cover(v1.DeletionStepStatus_name, func(n int32) int32 {
		return int32(grpcin.DeletionStepStatuses.Wire(grpcin.DeletionStepStatuses.Port(v1.DeletionStepStatus(n))))
	})
	cover(v1.PurgePart_name, func(n int32) int32 {
		return int32(grpcin.PurgeParts.Wire(grpcin.PurgeParts.Port(v1.PurgePart(n))))
	})
}
