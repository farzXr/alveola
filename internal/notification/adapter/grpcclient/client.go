// Package grpcclient — реализация порта Notifications вызовами gRPC
// (R2.5.1): монолит подставляет её вместо notificationapp, остальной код
// не меняется — порт зеркалит .proto, ради этого он и зеркалит.
package grpcclient

import (
	"context"
	"fmt"

	"google.golang.org/grpc"

	v1 "alveola/gen/alveola/notifications/v1"
	"alveola/internal/notification/adapter/grpcconv"
	"alveola/internal/notification/port"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

var _ port.Notifications = (*Client)(nil)

// idempotent — методы, которые можно повторять при обрыве: чтения и
// очистки (идемпотентны по data_request_id, повтор ожидаем со стороны
// процедур R1.5). Запись канала и настроек не повторяется: ответ мог
// потеряться после фиксации.
var idempotent = []string{
	"ListContactChannels", "GetNotificationLog", "GetChannelPreferences", "GetPushPolicy", "GetPushConfig",
	"PurgeTenantData", "PurgeUserData",
}

// Client — порт поверх соединения с сервисом.
type Client struct {
	rpc v1.NotificationsServiceClient
}

// New — клиент поверх готового соединения.
func New(conn grpc.ClientConnInterface) *Client {
	return &Client{rpc: v1.NewNotificationsServiceClient(conn)}
}

// Dial — соединение с сервисом и клиент поверх него. Соединение ленивое:
// недоступный сервис не мешает запуску, вызовы отвечают Unavailable.
func Dial(addr string, cfg config.GRPC) (*Client, func(), error) {
	conn, err := grpcx.Dial(addr, cfg, v1.NotificationsService_ServiceDesc.ServiceName, idempotent...)
	if err != nil {
		return nil, nil, fmt.Errorf("соединение с Notifications: %w", err)
	}
	return New(conn), func() {
		_ = conn.Close() //nolint:errcheck // остановка процесса: вызовы завершены, ошибку некому обработать
	}, nil
}

// AddContactChannel — порт.
func (c *Client) AddContactChannel(ctx context.Context, r port.AddContactChannelRequest) (port.AddContactChannelResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncAddContactChannelRequest, c.rpc.AddContactChannel, grpcconv.DecAddContactChannelResponse)
}

// VerifyContactChannel — порт.
func (c *Client) VerifyContactChannel(ctx context.Context, r port.VerifyContactChannelRequest) (port.VerifyContactChannelResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncVerifyContactChannelRequest, c.rpc.VerifyContactChannel, grpcconv.DecVerifyContactChannelResponse)
}

// ListContactChannels — порт.
func (c *Client) ListContactChannels(ctx context.Context, r port.ListContactChannelsRequest) (port.ListContactChannelsResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncListContactChannelsRequest, c.rpc.ListContactChannels, grpcconv.DecListContactChannelsResponse)
}

// RemoveContactChannel — порт.
func (c *Client) RemoveContactChannel(ctx context.Context, r port.RemoveContactChannelRequest) (port.RemoveContactChannelResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncRemoveContactChannelRequest, c.rpc.RemoveContactChannel, grpcconv.DecRemoveContactChannelResponse)
}

// GetNotificationLog — порт.
func (c *Client) GetNotificationLog(ctx context.Context, r port.GetNotificationLogRequest) (port.GetNotificationLogResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncGetNotificationLogRequest, c.rpc.GetNotificationLog, grpcconv.DecGetNotificationLogResponse)
}

// GetChannelPreferences — порт.
func (c *Client) GetChannelPreferences(ctx context.Context, r port.GetChannelPreferencesRequest) (port.GetChannelPreferencesResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncGetChannelPreferencesRequest, c.rpc.GetChannelPreferences, grpcconv.DecGetChannelPreferencesResponse)
}

// SetChannelPreferences — порт.
func (c *Client) SetChannelPreferences(ctx context.Context, r port.SetChannelPreferencesRequest) (port.SetChannelPreferencesResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncSetChannelPreferencesRequest, c.rpc.SetChannelPreferences, grpcconv.DecSetChannelPreferencesResponse)
}

// GetPushConfig — порт.
func (c *Client) GetPushConfig(ctx context.Context, r port.GetPushConfigRequest) (port.GetPushConfigResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncGetPushConfigRequest, c.rpc.GetPushConfig, grpcconv.DecGetPushConfigResponse)
}

// GetPushPolicy — порт.
func (c *Client) GetPushPolicy(ctx context.Context, r port.GetPushPolicyRequest) (port.GetPushPolicyResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncGetPushPolicyRequest, c.rpc.GetPushPolicy, grpcconv.DecGetPushPolicyResponse)
}

// SetPushPolicy — порт.
func (c *Client) SetPushPolicy(ctx context.Context, r port.SetPushPolicyRequest) (port.SetPushPolicyResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncSetPushPolicyRequest, c.rpc.SetPushPolicy, grpcconv.DecSetPushPolicyResponse)
}

// PurgeTenantData — порт.
func (c *Client) PurgeTenantData(ctx context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncPurgeTenantDataRequest, c.rpc.PurgeTenantData, grpcconv.DecPurgeTenantDataResponse)
}

// PurgeUserData — порт.
func (c *Client) PurgeUserData(ctx context.Context, r port.PurgeUserDataRequest) (port.PurgeUserDataResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, grpcconv.EncPurgeUserDataRequest, c.rpc.PurgeUserData, grpcconv.DecPurgeUserDataResponse)
}
