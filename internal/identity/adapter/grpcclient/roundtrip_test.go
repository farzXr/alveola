package grpcclient_test

import (
	"context"
	"log/slog"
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

	v1 "alveola/gen/alveola/identity/v1"
	"alveola/internal/identity/adapter/grpcclient"
	"alveola/internal/identity/adapter/grpcin"
	"alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

// fake — порт, запоминающий запрос и отдающий заданный ответ.
type fake struct {
	asked any

	resolved port.ResolveSubjectResponse
	sso      port.SsoConfig
	err      error
}

func (f *fake) ResolveSubject(_ context.Context, r port.ResolveSubjectRequest) (port.ResolveSubjectResponse, error) {
	f.asked = r
	return f.resolved, f.err
}

func (f *fake) RequestPasswordReset(_ context.Context, r port.RequestPasswordResetRequest) (port.RequestPasswordResetResponse, error) {
	f.asked = r
	return port.RequestPasswordResetResponse{}, f.err
}

func (f *fake) DeleteByTenant(_ context.Context, r port.DeleteByTenantRequest) (port.DeleteByTenantResponse, error) {
	f.asked = r
	return port.DeleteByTenantResponse{DeletedProfiles: 4, DeletedIdpUsers: 3}, f.err
}

func (f *fake) DeleteUser(_ context.Context, r port.DeleteUserRequest) (port.DeleteUserResponse, error) {
	f.asked = r
	return port.DeleteUserResponse{Deleted: true}, f.err
}

func (f *fake) GetSsoConfig(_ context.Context, r port.GetSsoConfigRequest) (port.GetSsoConfigResponse, error) {
	f.asked = r
	return port.GetSsoConfigResponse{Config: f.sso}, f.err
}

func (f *fake) UpdateSsoConfig(_ context.Context, r port.UpdateSsoConfigRequest) (port.UpdateSsoConfigResponse, error) {
	f.asked = r
	return port.UpdateSsoConfigResponse{Config: f.sso}, f.err
}

func (f *fake) CheckFederatedLogin(_ context.Context, r port.CheckFederatedLoginRequest) (port.CheckFederatedLoginResponse, error) {
	f.asked = r
	return port.CheckFederatedLoginResponse{TenantID: f.resolved.TenantID}, f.err
}

var testCfg = config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}

// serve — сервер процесса, как в сервисе identity: методы входа без
// x-tenant-id.
func serve(t *testing.T, f *fake) string {
	t.Helper()
	s := grpcx.NewServer(testCfg, slog.New(slog.DiscardHandler), grpcx.WithoutTenant(grpcin.SystemMethods...))
	grpcin.New(f).Register(s.Registrar())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	return s.Addr()
}

func dial(t *testing.T, f *fake) *grpcclient.Client {
	t.Helper()
	c, closeConn, err := grpcclient.Dial(serve(t, f), testCfg)
	require.NoError(t, err)
	t.Cleanup(closeConn)
	return c
}

// same сравнивает значения порта поле за полем (моменты — по Equal).
func same(t *testing.T, want, got any) {
	t.Helper()
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("значение изменилось при переходе контракта (-было +стало):\n%s", d)
	}
}

// Каждый метод порта: запрос доходит до порта сервера, ответ — до
// вызывающего без потерь (R2.5.6).
func TestRoundTrip(t *testing.T) {
	t.Parallel()
	tenant, user, request := uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 11, 8, 9, 30, 15, 123456789, time.UTC)
	verified := at.Add(time.Hour)
	f := &fake{
		resolved: port.ResolveSubjectResponse{TenantID: tenant, Created: true, Profile: port.ProfileInfo{
			UserID: user, IdpSubjectID: "sub-1", Email: "anna@example.org", DisplayName: "Анна Петрова",
			EmailVerified: true, CreatedAt: at, IdpAlias: "sso-gymnasium"}},
		sso: port.SsoConfig{Enabled: true, Protocol: port.SsoProtocolSAML, MetadataURL: "https://idp.example.org/metadata",
			ClientID: "alveola-console", AllowedEmailDomains: []string{"example.org", "school.example.org"},
			IdpAlias: "sso-" + tenant.String(), LoginURL: "https://console.example.org/login/sso",
			Status: port.SsoError, LastError: "metadata unreachable", VerifiedAt: &verified, ETag: "\"v7\""},
	}
	c := dial(t, f)
	ctx := t.Context()

	resolve := port.ResolveSubjectRequest{IdpSubjectID: "sub-1", Email: "anna@example.org", GivenName: "Анна",
		FamilyName: "Петрова", IdpAlias: "sso-gymnasium", TenantID: tenant, EmailVerified: true}
	got, err := c.ResolveSubject(ctx, resolve)
	require.NoError(t, err)
	same(t, resolve, f.asked)
	same(t, f.resolved, got)

	reset := port.RequestPasswordResetRequest{Email: "anna@example.org"}
	_, err = c.RequestPasswordReset(ctx, reset)
	require.NoError(t, err)
	same(t, reset, f.asked)

	byTenant := port.DeleteByTenantRequest{TenantID: tenant, DataRequestID: request}
	deleted, err := c.DeleteByTenant(ctx, byTenant)
	require.NoError(t, err)
	same(t, byTenant, f.asked)
	same(t, port.DeleteByTenantResponse{DeletedProfiles: 4, DeletedIdpUsers: 3}, deleted)

	delUser := port.DeleteUserRequest{TenantID: tenant, UserID: user, DataRequestID: request}
	gone, err := c.DeleteUser(ctx, delUser)
	require.NoError(t, err)
	same(t, delUser, f.asked)
	same(t, port.DeleteUserResponse{Deleted: true}, gone)

	getSso := port.GetSsoConfigRequest{TenantID: tenant}
	cfg, err := c.GetSsoConfig(ctx, getSso)
	require.NoError(t, err)
	same(t, getSso, f.asked)
	same(t, f.sso, cfg.Config)

	update := port.UpdateSsoConfigRequest{TenantID: tenant, Config: f.sso, ClientSecret: "client-value-for-test",
		IfMatch: "\"v6\""}
	updated, err := c.UpdateSsoConfig(ctx, update)
	require.NoError(t, err)
	same(t, update, f.asked)
	same(t, f.sso, updated.Config)

	check := port.CheckFederatedLoginRequest{IdpAlias: "sso-gymnasium", TenantID: tenant, Email: "anna@example.org",
		Completed: true}
	admitted, err := c.CheckFederatedLogin(ctx, check)
	require.NoError(t, err)
	same(t, check, f.asked)
	same(t, port.CheckFederatedLoginResponse{TenantID: tenant}, admitted)
}

// Пустые значения тоже доходят пустыми: пользователь без организации,
// настройки без проверки входа.
func TestRoundTrip_Empty(t *testing.T) {
	t.Parallel()
	f := &fake{resolved: port.ResolveSubjectResponse{Profile: port.ProfileInfo{IdpSubjectID: "sub-2"}},
		sso: port.SsoConfig{Status: port.SsoNotConfigured, AllowedEmailDomains: []string{}}}
	c := dial(t, f)

	got, err := c.ResolveSubject(t.Context(), port.ResolveSubjectRequest{IdpSubjectID: "sub-2"})
	require.NoError(t, err)
	same(t, port.ResolveSubjectRequest{IdpSubjectID: "sub-2"}, f.asked)
	same(t, f.resolved, got)

	cfg, err := c.GetSsoConfig(t.Context(), port.GetSsoConfigRequest{TenantID: uuid.New()})
	require.NoError(t, err)
	same(t, f.sso, cfg.Config)
}

// Вид ошибки порта и её поля переживают границу процесса.
func TestRoundTrip_ErrorKind(t *testing.T) {
	t.Parallel()
	c := dial(t, &fake{err: apperr.New(apperr.PreconditionFailed, "версия настроек устарела")})
	_, err := c.UpdateSsoConfig(t.Context(), port.UpdateSsoConfigRequest{TenantID: uuid.New(), IfMatch: "\"v1\""})
	assert.Equal(t, apperr.PreconditionFailed, apperr.KindOf(err))
}

// Организация заголовка обязана совпадать с организацией тела; методы
// входа вызываются без заголовка.
func TestTenantHeader(t *testing.T) {
	t.Parallel()
	f := &fake{}
	conn, err := grpcx.Dial(serve(t, f), testCfg, v1.IdentityService_ServiceDesc.ServiceName)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // конец теста
	rpc := v1.NewIdentityServiceClient(conn)

	ctx := grpcx.WithTenant(t.Context(), uuid.New())
	_, err = rpc.DeleteByTenant(ctx, &v1.DeleteByTenantRequest{TenantId: uuid.NewString()})
	assert.Equal(t, apperr.Forbidden, apperr.KindOf(err))
	assert.Nil(t, f.asked, "порт не вызван")

	_, err = rpc.GetSsoConfig(t.Context(), &v1.GetSsoConfigRequest{TenantId: uuid.NewString()})
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err), "без заголовка")

	_, err = rpc.ResolveSubject(t.Context(), &v1.ResolveSubjectRequest{IdpSubjectId: "sub-3"})
	assert.NoError(t, err)
}

// Методы без метода порта — UNIMPLEMENTED (R2.5.6: VerifyStepUp и
// CreateUserForInvitation объявлены, но не реализуются). Соединение без
// перехватчиков grpcx: нужен код статуса, а не вид ошибки порта.
func TestUnimplemented(t *testing.T) {
	t.Parallel()
	conn, err := grpc.NewClient(serve(t, &fake{}), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // конец теста
	rpc := v1.NewIdentityServiceClient(conn)
	tenant := uuid.New()

	_, err = rpc.VerifyStepUp(grpcx.WithTenant(t.Context(), tenant), &v1.VerifyStepUpRequest{TenantId: tenant.String()})
	assert.Equal(t, codes.Unimplemented, status.Code(err))
	_, err = rpc.CreateUserForInvitation(t.Context(), &v1.CreateUserForInvitationRequest{TenantId: tenant.String()})
	assert.Equal(t, codes.Unimplemented, status.Code(err), "без заголовка, как разрешает контракт")
}

// Каждое значение перечислений контракта имеет значение порта.
func TestEnums_CoverContract(t *testing.T) {
	t.Parallel()
	for num, name := range v1.SsoProtocol_name {
		if num != 0 {
			assert.Equal(t, v1.SsoProtocol(num), grpcin.Protocols.Wire(grpcin.Protocols.Port(v1.SsoProtocol(num))), name)
		}
	}
	for num, name := range v1.SsoStatus_name {
		if num != 0 {
			assert.Equal(t, v1.SsoStatus(num), grpcin.SsoStatuses.Wire(grpcin.SsoStatuses.Port(v1.SsoStatus(num))), name)
		}
	}
}
