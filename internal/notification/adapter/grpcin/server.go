// Package grpcin — сервер alveola.notifications.v1.NotificationsService
// поверх порта модуля (R2.5.1). Тело каждого метода — один вызов
// grpcx.Handle: разбор, сверка организации, порт, ответ. SendSystemNotification
// в порту нет (системные письма идут из обработчика событий модуля), и
// метод остаётся UNIMPLEMENTED: на него нет вызывающих.
package grpcin

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/grpc"

	v1 "alveola/gen/alveola/notifications/v1"
	"alveola/internal/notification/adapter/grpcconv"
	"alveola/internal/notification/port"
	"alveola/internal/platform/grpcx"
)

// Server — реализация контракта поверх порта.
type Server struct {
	v1.UnimplementedNotificationsServiceServer

	notifications port.Notifications
}

// New собирает сервер.
func New(notifications port.Notifications) *Server { return &Server{notifications: notifications} }

// Register регистрирует сервер в общем gRPC-сервере процесса.
func (s *Server) Register(r grpc.ServiceRegistrar) { v1.RegisterNotificationsServiceServer(r, s) }

// AddContactChannel — RPC.
func (s *Server) AddContactChannel(ctx context.Context, in *v1.AddContactChannelRequest) (*v1.AddContactChannelResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecAddContactChannelRequest,
		func(r port.AddContactChannelRequest) uuid.UUID { return r.TenantID },
		s.notifications.AddContactChannel, grpcconv.EncAddContactChannelResponse)
}

// VerifyContactChannel — RPC.
func (s *Server) VerifyContactChannel(ctx context.Context, in *v1.VerifyContactChannelRequest) (*v1.VerifyContactChannelResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecVerifyContactChannelRequest,
		func(r port.VerifyContactChannelRequest) uuid.UUID { return r.TenantID },
		s.notifications.VerifyContactChannel, grpcconv.EncVerifyContactChannelResponse)
}

// ListContactChannels — RPC.
func (s *Server) ListContactChannels(ctx context.Context, in *v1.ListContactChannelsRequest) (*v1.ListContactChannelsResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecListContactChannelsRequest,
		func(r port.ListContactChannelsRequest) uuid.UUID { return r.TenantID },
		s.notifications.ListContactChannels, grpcconv.EncListContactChannelsResponse)
}

// RemoveContactChannel — RPC.
func (s *Server) RemoveContactChannel(ctx context.Context, in *v1.RemoveContactChannelRequest) (*v1.RemoveContactChannelResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecRemoveContactChannelRequest,
		func(r port.RemoveContactChannelRequest) uuid.UUID { return r.TenantID },
		s.notifications.RemoveContactChannel, grpcconv.EncRemoveContactChannelResponse)
}

// GetNotificationLog — RPC.
func (s *Server) GetNotificationLog(ctx context.Context, in *v1.GetNotificationLogRequest) (*v1.GetNotificationLogResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecGetNotificationLogRequest,
		func(r port.GetNotificationLogRequest) uuid.UUID { return r.TenantID },
		s.notifications.GetNotificationLog, grpcconv.EncGetNotificationLogResponse)
}

// GetChannelPreferences — RPC.
func (s *Server) GetChannelPreferences(ctx context.Context, in *v1.GetChannelPreferencesRequest) (*v1.GetChannelPreferencesResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecGetChannelPreferencesRequest,
		func(r port.GetChannelPreferencesRequest) uuid.UUID { return r.TenantID },
		s.notifications.GetChannelPreferences, grpcconv.EncGetChannelPreferencesResponse)
}

// SetChannelPreferences — RPC.
func (s *Server) SetChannelPreferences(ctx context.Context, in *v1.SetChannelPreferencesRequest) (*v1.SetChannelPreferencesResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecSetChannelPreferencesRequest,
		func(r port.SetChannelPreferencesRequest) uuid.UUID { return r.TenantID },
		s.notifications.SetChannelPreferences, grpcconv.EncSetChannelPreferencesResponse)
}

// GetPushConfig — RPC.
func (s *Server) GetPushConfig(ctx context.Context, in *v1.GetPushConfigRequest) (*v1.GetPushConfigResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecGetPushConfigRequest,
		func(r port.GetPushConfigRequest) uuid.UUID { return r.TenantID },
		s.notifications.GetPushConfig, grpcconv.EncGetPushConfigResponse)
}

// GetPushPolicy — RPC.
func (s *Server) GetPushPolicy(ctx context.Context, in *v1.GetPushPolicyRequest) (*v1.GetPushPolicyResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecGetPushPolicyRequest,
		func(r port.GetPushPolicyRequest) uuid.UUID { return r.TenantID },
		s.notifications.GetPushPolicy, grpcconv.EncGetPushPolicyResponse)
}

// SetPushPolicy — RPC.
func (s *Server) SetPushPolicy(ctx context.Context, in *v1.SetPushPolicyRequest) (*v1.SetPushPolicyResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecSetPushPolicyRequest,
		func(r port.SetPushPolicyRequest) uuid.UUID { return r.TenantID },
		s.notifications.SetPushPolicy, grpcconv.EncSetPushPolicyResponse)
}

// PurgeTenantData — RPC.
func (s *Server) PurgeTenantData(ctx context.Context, in *v1.PurgeTenantDataRequest) (*v1.PurgeTenantDataResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecPurgeTenantDataRequest,
		func(r port.PurgeTenantDataRequest) uuid.UUID { return r.TenantID },
		s.notifications.PurgeTenantData, grpcconv.EncPurgeTenantDataResponse)
}

// PurgeUserData — RPC.
func (s *Server) PurgeUserData(ctx context.Context, in *v1.PurgeUserDataRequest) (*v1.PurgeUserDataResponse, error) {
	return grpcx.Handle(ctx, in, grpcconv.DecPurgeUserDataRequest,
		func(r port.PurgeUserDataRequest) uuid.UUID { return r.TenantID },
		s.notifications.PurgeUserData, grpcconv.EncPurgeUserDataResponse)
}
