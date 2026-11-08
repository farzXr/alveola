// Package grpcclient — порт Identity (port.Identity) вызовами gRPC
// alveola.identity.v1.IdentityService (R2.5.6): вызывающий модуль
// получает тот же интерфейс, что и в процессе, а запрос и ответ
// проходят контракт без потерь.
package grpcclient

import (
	"context"
	"fmt"

	"google.golang.org/grpc"

	v1 "alveola/gen/alveola/identity/v1"
	"alveola/internal/identity/adapter/grpcin"
	"alveola/internal/identity/port"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

var _ port.Identity = (*Client)(nil)

// Client — порт поверх соединения с Identity.
type Client struct {
	rpc v1.IdentityServiceClient
}

// New — клиент поверх готового соединения.
func New(conn grpc.ClientConnInterface) *Client {
	return &Client{rpc: v1.NewIdentityServiceClient(conn)}
}

// Dial — соединение с Identity и клиент поверх него. Повторяются при
// обрыве чтения (GetSsoConfig, CheckFederatedLogin), шаги саги удаления,
// идемпотентные по построению (DeleteByTenant, DeleteUser), и
// ResolveSubject: профиль создаётся при первом входе и обновляется из
// утверждений при каждом, повтор равен повторному входу. Письмо
// восстановления доступа и изменение настроек федерации (If-Match) не
// повторяются: второе исполнение — второе письмо либо отказ по версии.
func Dial(addr string, cfg config.GRPC) (*Client, func(), error) {
	conn, err := grpcx.Dial(addr, cfg, v1.IdentityService_ServiceDesc.ServiceName,
		"ResolveSubject", "GetSsoConfig", "CheckFederatedLogin", "DeleteByTenant", "DeleteUser")
	if err != nil {
		return nil, nil, fmt.Errorf("соединение с Identity: %w", err)
	}
	return New(conn), func() {
		_ = conn.Close() //nolint:errcheck // остановка процесса: вызовы завершены, ошибку некому обработать
	}, nil
}

// ResolveSubject — порт.
func (c *Client) ResolveSubject(ctx context.Context, r port.ResolveSubjectRequest) (port.ResolveSubjectResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.ResolveSubjectRequest) *v1.ResolveSubjectRequest {
		return &v1.ResolveSubjectRequest{IdpSubjectId: r.IdpSubjectID, Email: r.Email, GivenName: r.GivenName,
			FamilyName: r.FamilyName, IdpAlias: r.IdpAlias, TenantId: grpcx.IDString(r.TenantID),
			EmailVerified: r.EmailVerified}
	}, c.rpc.ResolveSubject, func(in *v1.ResolveSubjectResponse) (port.ResolveSubjectResponse, error) {
		p, err := grpcin.DecProfile(in.GetProfile())
		if err != nil {
			return port.ResolveSubjectResponse{}, err
		}
		out := port.ResolveSubjectResponse{Profile: p, Created: in.GetCreated()}
		err = grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	})
}

// RequestPasswordReset — порт.
func (c *Client) RequestPasswordReset(ctx context.Context, r port.RequestPasswordResetRequest) (port.RequestPasswordResetResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.RequestPasswordResetRequest) *v1.RequestPasswordResetRequest {
		return &v1.RequestPasswordResetRequest{Email: r.Email}
	}, c.rpc.RequestPasswordReset, func(*v1.RequestPasswordResetResponse) (port.RequestPasswordResetResponse, error) {
		return port.RequestPasswordResetResponse{}, nil
	})
}

// DeleteByTenant — порт.
func (c *Client) DeleteByTenant(ctx context.Context, r port.DeleteByTenantRequest) (port.DeleteByTenantResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.DeleteByTenantRequest) *v1.DeleteByTenantRequest {
		return &v1.DeleteByTenantRequest{TenantId: grpcx.IDString(r.TenantID), DataRequestId: grpcx.IDString(r.DataRequestID)}
	}, c.rpc.DeleteByTenant, func(in *v1.DeleteByTenantResponse) (port.DeleteByTenantResponse, error) {
		return port.DeleteByTenantResponse{DeletedProfiles: in.GetDeletedProfiles(), DeletedIdpUsers: in.GetDeletedIdpUsers()}, nil
	})
}

// DeleteUser — порт.
func (c *Client) DeleteUser(ctx context.Context, r port.DeleteUserRequest) (port.DeleteUserResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.DeleteUserRequest) *v1.DeleteUserRequest {
		return &v1.DeleteUserRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID),
			DataRequestId: grpcx.IDString(r.DataRequestID)}
	}, c.rpc.DeleteUser, func(in *v1.DeleteUserResponse) (port.DeleteUserResponse, error) {
		return port.DeleteUserResponse{Deleted: in.GetDeleted()}, nil
	})
}

// GetSsoConfig — порт.
func (c *Client) GetSsoConfig(ctx context.Context, r port.GetSsoConfigRequest) (port.GetSsoConfigResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetSsoConfigRequest) *v1.GetSsoConfigRequest {
		return &v1.GetSsoConfigRequest{TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.GetSsoConfig, func(in *v1.GetSsoConfigResponse) (port.GetSsoConfigResponse, error) {
		return port.GetSsoConfigResponse{Config: grpcin.DecSsoConfig(in.GetConfig())}, nil
	})
}

// UpdateSsoConfig — порт.
func (c *Client) UpdateSsoConfig(ctx context.Context, r port.UpdateSsoConfigRequest) (port.UpdateSsoConfigResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.UpdateSsoConfigRequest) *v1.UpdateSsoConfigRequest {
		return &v1.UpdateSsoConfigRequest{TenantId: grpcx.IDString(r.TenantID), Config: grpcin.EncSsoConfig(r.Config),
			ClientSecret: r.ClientSecret, IfMatch: r.IfMatch}
	}, c.rpc.UpdateSsoConfig, func(in *v1.UpdateSsoConfigResponse) (port.UpdateSsoConfigResponse, error) {
		return port.UpdateSsoConfigResponse{Config: grpcin.DecSsoConfig(in.GetConfig())}, nil
	})
}

// CheckFederatedLogin — порт.
func (c *Client) CheckFederatedLogin(ctx context.Context, r port.CheckFederatedLoginRequest) (port.CheckFederatedLoginResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.CheckFederatedLoginRequest) *v1.CheckFederatedLoginRequest {
		return &v1.CheckFederatedLoginRequest{IdpAlias: r.IdpAlias, TenantId: grpcx.IDString(r.TenantID), Email: r.Email,
			Completed: r.Completed}
	}, c.rpc.CheckFederatedLogin, func(in *v1.CheckFederatedLoginResponse) (port.CheckFederatedLoginResponse, error) {
		var out port.CheckFederatedLoginResponse
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	})
}
