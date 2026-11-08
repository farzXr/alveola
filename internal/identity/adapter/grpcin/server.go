// Package grpcin — сервер alveola.identity.v1.IdentityService поверх порта
// модуля Identity (R2.5.6): методы, объявленные в port.Identity, — вход,
// восстановление доступа, шаги саги удаления данных и федерация
// корпоративного провайдера. Остальные RPC контракта — UNIMPLEMENTED:
// профиль и отключение учётной записи — до задач, которые их реализуют;
// VerifyStepUp и CreateUserForInvitation не вызываются по построению
// (identity.proto) и по решению R2.5.6 остаются объявленными без
// реализации. Неизвестный вызывающий узнаёт об этом сразу, а не получает
// заглушку.
package grpcin

import (
	"context"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "alveola/gen/alveola/identity/v1"
	"alveola/internal/identity/port"
	"alveola/internal/platform/grpcx"
)

// Server — реализация контракта поверх порта.
type Server struct {
	v1.UnimplementedIdentityServiceServer

	identity port.Identity
}

// New собирает сервер.
func New(identity port.Identity) *Server { return &Server{identity: identity} }

// Register регистрирует сервер в общем gRPC-сервере процесса.
func (s *Server) Register(r grpc.ServiceRegistrar) { v1.RegisterIdentityServiceServer(r, s) }

func method(name string) string { return "/" + v1.IdentityService_ServiceDesc.ServiceName + "/" + name }

// SystemMethods — методы без x-tenant-id (grpcx.WithoutTenant), как их
// перечисляет identity.proto: на первом входе, при приёме приглашения и
// при восстановлении доступа организация ещё не известна, а допуск
// федерированного входа её и определяет — по псевдониму провайдера.
// CreateUserForInvitation — UNIMPLEMENTED, но в перечне: вызов без
// заголовка получает UNIMPLEMENTED, а не отказ по заголовку.
var SystemMethods = []string{
	method("ResolveSubject"),
	method("CreateUserForInvitation"),
	method("RequestPasswordReset"),
	method("CheckFederatedLogin"),
}

// ResolveSubject — RPC. Без x-tenant-id: организация утверждения в теле
// может быть пустой (пользователь ещё не состоит в организации).
func (s *Server) ResolveSubject(ctx context.Context, in *v1.ResolveSubjectRequest) (*v1.ResolveSubjectResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.ResolveSubjectRequest) (port.ResolveSubjectRequest, error) {
		out := port.ResolveSubjectRequest{IdpSubjectID: in.GetIdpSubjectId(), Email: in.GetEmail(),
			GivenName: in.GetGivenName(), FamilyName: in.GetFamilyName(), IdpAlias: in.GetIdpAlias(),
			EmailVerified: in.GetEmailVerified()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, s.identity.ResolveSubject, func(r port.ResolveSubjectResponse) *v1.ResolveSubjectResponse {
		return &v1.ResolveSubjectResponse{Profile: EncProfile(r.Profile), TenantId: grpcx.IDString(r.TenantID),
			Created: r.Created}
	})
}

// RequestPasswordReset — RPC. Без x-tenant-id: пользователь не вошёл.
func (s *Server) RequestPasswordReset(ctx context.Context, in *v1.RequestPasswordResetRequest) (*v1.RequestPasswordResetResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.RequestPasswordResetRequest) (port.RequestPasswordResetRequest, error) {
		return port.RequestPasswordResetRequest{Email: in.GetEmail()}, nil
	}, s.identity.RequestPasswordReset, func(port.RequestPasswordResetResponse) *v1.RequestPasswordResetResponse {
		return &v1.RequestPasswordResetResponse{}
	})
}

// DeleteByTenant — RPC: шаг саги удаления данных организации.
func (s *Server) DeleteByTenant(ctx context.Context, in *v1.DeleteByTenantRequest) (*v1.DeleteByTenantResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.DeleteByTenantRequest) (port.DeleteByTenantRequest, error) {
		var out port.DeleteByTenantRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDataRequestId(), Into: &out.DataRequestID})
		return out, err
	}, func(r port.DeleteByTenantRequest) uuid.UUID { return r.TenantID }, s.identity.DeleteByTenant,
		func(r port.DeleteByTenantResponse) *v1.DeleteByTenantResponse {
			return &v1.DeleteByTenantResponse{DeletedProfiles: r.DeletedProfiles, DeletedIdpUsers: r.DeletedIdpUsers}
		})
}

// DeleteUser — RPC: шаг исполнения права субъекта. Поле already_absent
// порт не различает (Deleted — удалена этим вызовом либо раньше) и
// остаётся пустым.
func (s *Server) DeleteUser(ctx context.Context, in *v1.DeleteUserRequest) (*v1.DeleteUserResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.DeleteUserRequest) (port.DeleteUserRequest, error) {
		var out port.DeleteUserRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID},
			grpcx.IDField{Value: in.GetDataRequestId(), Into: &out.DataRequestID})
		return out, err
	}, func(r port.DeleteUserRequest) uuid.UUID { return r.TenantID }, s.identity.DeleteUser,
		func(r port.DeleteUserResponse) *v1.DeleteUserResponse {
			return &v1.DeleteUserResponse{Deleted: r.Deleted}
		})
}

// GetSsoConfig — RPC.
func (s *Server) GetSsoConfig(ctx context.Context, in *v1.GetSsoConfigRequest) (*v1.GetSsoConfigResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetSsoConfigRequest) (port.GetSsoConfigRequest, error) {
		var out port.GetSsoConfigRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.GetSsoConfigRequest) uuid.UUID { return r.TenantID }, s.identity.GetSsoConfig,
		func(r port.GetSsoConfigResponse) *v1.GetSsoConfigResponse {
			return &v1.GetSsoConfigResponse{Config: EncSsoConfig(r.Config)}
		})
}

// UpdateSsoConfig — RPC. Поле idempotency_key порт не принимает: версию
// настроек сверяет if_match.
func (s *Server) UpdateSsoConfig(ctx context.Context, in *v1.UpdateSsoConfigRequest) (*v1.UpdateSsoConfigResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.UpdateSsoConfigRequest) (port.UpdateSsoConfigRequest, error) {
		out := port.UpdateSsoConfigRequest{Config: DecSsoConfig(in.GetConfig()), ClientSecret: in.GetClientSecret(),
			IfMatch: in.GetIfMatch()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.UpdateSsoConfigRequest) uuid.UUID { return r.TenantID }, s.identity.UpdateSsoConfig,
		func(r port.UpdateSsoConfigResponse) *v1.UpdateSsoConfigResponse {
			return &v1.UpdateSsoConfigResponse{Config: EncSsoConfig(r.Config)}
		})
}

// CheckFederatedLogin — RPC. Без x-tenant-id: организация выводится из
// псевдонима провайдера; организация утверждения в теле — предмет
// проверки, а не контекст вызова.
func (s *Server) CheckFederatedLogin(ctx context.Context, in *v1.CheckFederatedLoginRequest) (*v1.CheckFederatedLoginResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.CheckFederatedLoginRequest) (port.CheckFederatedLoginRequest, error) {
		out := port.CheckFederatedLoginRequest{IdpAlias: in.GetIdpAlias(), Email: in.GetEmail(), Completed: in.GetCompleted()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, s.identity.CheckFederatedLogin, func(r port.CheckFederatedLoginResponse) *v1.CheckFederatedLoginResponse {
		return &v1.CheckFederatedLoginResponse{TenantId: grpcx.IDString(r.TenantID)}
	})
}

// EncProfile — профиль в контракте (общий с клиентом). Поля mfa_enabled и
// last_login_at порт не ведёт.
func EncProfile(p port.ProfileInfo) *v1.Profile {
	return &v1.Profile{UserId: grpcx.IDString(p.UserID), IdpSubjectId: p.IdpSubjectID, Email: p.Email,
		DisplayName: p.DisplayName, EmailVerified: p.EmailVerified, CreatedAt: grpcx.Timestamp(p.CreatedAt),
		IdpAlias: p.IdpAlias}
}

// DecProfile — профиль в типах порта.
func DecProfile(p *v1.Profile) (port.ProfileInfo, error) {
	out := port.ProfileInfo{IdpSubjectID: p.GetIdpSubjectId(), Email: p.GetEmail(), DisplayName: p.GetDisplayName(),
		EmailVerified: p.GetEmailVerified(), CreatedAt: grpcx.Time(p.GetCreatedAt()), IdpAlias: p.GetIdpAlias()}
	err := grpcx.ParseIDs(grpcx.IDField{Value: p.GetUserId(), Into: &out.UserID})
	return out, err
}

// EncSsoConfig — настройки федерации в контракте (общий с клиентом).
func EncSsoConfig(c port.SsoConfig) *v1.SsoConfig {
	return &v1.SsoConfig{Enabled: c.Enabled, Protocol: Protocols.Wire(c.Protocol), MetadataUrl: c.MetadataURL,
		ClientId: c.ClientID, AllowedEmailDomains: c.AllowedEmailDomains, IdpAlias: c.IdpAlias, LoginUrl: c.LoginURL,
		Status: SsoStatuses.Wire(c.Status), LastError: c.LastError, VerifiedAt: timestampPtr(c.VerifiedAt), Etag: c.ETag}
}

// DecSsoConfig — настройки федерации в типах порта. Перечень доменов не
// nil, как у модуля (domain.NotConfigured): пустой перечень из вызова в
// процессе и через контракт неотличимы.
func DecSsoConfig(c *v1.SsoConfig) port.SsoConfig {
	return port.SsoConfig{Enabled: c.GetEnabled(), Protocol: Protocols.Port(c.GetProtocol()),
		MetadataURL: c.GetMetadataUrl(), ClientID: c.GetClientId(),
		AllowedEmailDomains: append([]string{}, c.GetAllowedEmailDomains()...), IdpAlias: c.GetIdpAlias(),
		LoginURL: c.GetLoginUrl(), Status: SsoStatuses.Port(c.GetStatus()), LastError: c.GetLastError(),
		VerifiedAt: timePtr(c.GetVerifiedAt()), ETag: c.GetEtag()}
}

// timestampPtr — необязательный момент: nil — поле не задано.
func timestampPtr(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

// timePtr — необязательный момент в типах порта.
func timePtr(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil {
		return nil
	}
	t := ts.AsTime()
	return &t
}

// Перечисления контракта, общие с клиентом (grpcclient).
var (
	Protocols = grpcx.NewEnum(map[port.SsoProtocol]v1.SsoProtocol{
		port.SsoProtocolOIDC: v1.SsoProtocol_SSO_PROTOCOL_OIDC,
		port.SsoProtocolSAML: v1.SsoProtocol_SSO_PROTOCOL_SAML,
	})
	SsoStatuses = grpcx.NewEnum(map[port.SsoStatus]v1.SsoStatus{
		port.SsoNotConfigured:       v1.SsoStatus_SSO_STATUS_NOT_CONFIGURED,
		port.SsoPendingVerification: v1.SsoStatus_SSO_STATUS_PENDING_VERIFICATION,
		port.SsoActive:              v1.SsoStatus_SSO_STATUS_ACTIVE,
		port.SsoError:               v1.SsoStatus_SSO_STATUS_ERROR,
	})
)
