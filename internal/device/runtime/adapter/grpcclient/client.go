// Package grpcclient — порт Device Runtime вызовами gRPC (R2.5.4):
// реализация port.DeviceRuntime для Gateway и планировщика монолита, когда
// модуль работает выделенным сервисом (services.device_runtime).
package grpcclient

import (
	"context"
	"fmt"

	"google.golang.org/grpc"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/deviceruntime/v1"
	"alveola/internal/device/runtime/adapter/grpcin"
	"alveola/internal/device/runtime/port"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

var _ port.DeviceRuntime = (*Client)(nil)

// Client — порт поверх соединения с Device Runtime.
type Client struct {
	rpc v1.DeviceRuntimeServiceClient
}

// New — клиент поверх готового соединения.
func New(conn grpc.ClientConnInterface) *Client {
	return &Client{rpc: v1.NewDeviceRuntimeServiceClient(conn)}
}

// Dial — соединение с Device Runtime и клиент поверх него. Повторяются при
// обрыве только чтения: постановка команды и удаление данных организации —
// нет (повтор постановки без ключа идемпотентности дал бы вторую команду).
func Dial(addr string, cfg config.GRPC) (*Client, func(), error) {
	conn, err := grpcx.Dial(addr, cfg, v1.DeviceRuntimeService_ServiceDesc.ServiceName,
		"GetDeviceStatus", "BatchGetDeviceStatus", "GetCommand", "ListCommands")
	if err != nil {
		return nil, nil, fmt.Errorf("соединение с Device Runtime: %w", err)
	}
	return New(conn), func() {
		_ = conn.Close() //nolint:errcheck // остановка процесса: вызовы завершены, ошибку некому обработать
	}, nil
}

// GetDeviceStatus — порт.
func (c *Client) GetDeviceStatus(ctx context.Context, r port.GetDeviceStatusRequest) (port.GetDeviceStatusResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetDeviceStatusRequest) *v1.GetDeviceStatusRequest {
		return &v1.GetDeviceStatusRequest{TenantId: grpcx.IDString(r.TenantID), DeviceId: grpcx.IDString(r.DeviceID)}
	}, c.rpc.GetDeviceStatus, func(in *v1.GetDeviceStatusResponse) (port.GetDeviceStatusResponse, error) {
		conn, err := decConnectivity(in.GetConnectivity())
		return port.GetDeviceStatusResponse{Connectivity: conn}, err
	})
}

// BatchGetDeviceStatus — порт.
func (c *Client) BatchGetDeviceStatus(ctx context.Context, r port.BatchGetDeviceStatusRequest) (port.BatchGetDeviceStatusResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.BatchGetDeviceStatusRequest) *v1.BatchGetDeviceStatusRequest {
		return &v1.BatchGetDeviceStatusRequest{TenantId: grpcx.IDString(r.TenantID), DeviceIds: grpcx.IDStrings(r.DeviceIDs)}
	}, c.rpc.BatchGetDeviceStatus, func(in *v1.BatchGetDeviceStatusResponse) (port.BatchGetDeviceStatusResponse, error) {
		out := port.BatchGetDeviceStatusResponse{Items: make([]port.DeviceConnectivity, 0, len(in.GetItems()))}
		for _, it := range in.GetItems() {
			conn, err := decConnectivity(it)
			if err != nil {
				return out, err
			}
			out.Items = append(out.Items, conn)
		}
		return out, nil
	})
}

// EnqueueCommand — порт.
func (c *Client) EnqueueCommand(ctx context.Context, r port.EnqueueCommandRequest) (port.EnqueueCommandResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.EnqueueCommandRequest) *v1.EnqueueCommandRequest {
		return &v1.EnqueueCommandRequest{TenantId: grpcx.IDString(r.TenantID), DeviceId: grpcx.IDString(r.DeviceID),
			Kind: grpcin.Kinds.Wire(r.Kind), TelemetryIntervalSec: r.TelemetryIntervalSec,
			RequestedBy: grpcin.EncActor(r.RequestedBy), IdempotencyKey: r.IdempotencyKey}
	}, c.rpc.EnqueueCommand, func(in *v1.EnqueueCommandResponse) (port.EnqueueCommandResponse, error) {
		cmd, err := decCommand(in.GetCommand())
		return port.EnqueueCommandResponse{Command: cmd}, err
	})
}

// GetCommand — порт.
func (c *Client) GetCommand(ctx context.Context, r port.GetCommandRequest) (port.GetCommandResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetCommandRequest) *v1.GetCommandRequest {
		return &v1.GetCommandRequest{TenantId: grpcx.IDString(r.TenantID), CommandId: grpcx.IDString(r.CommandID)}
	}, c.rpc.GetCommand, func(in *v1.GetCommandResponse) (port.GetCommandResponse, error) {
		cmd, err := decCommand(in.GetCommand())
		return port.GetCommandResponse{Command: cmd}, err
	})
}

// ListCommands — порт.
func (c *Client) ListCommands(ctx context.Context, r port.ListCommandsRequest) (port.ListCommandsResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ListCommandsRequest) *v1.ListCommandsRequest {
		return &v1.ListCommandsRequest{TenantId: grpcx.IDString(r.TenantID), DeviceId: grpcx.IDString(r.DeviceID),
			Page: &commonv1.PageRequest{Cursor: r.Page.Cursor, Limit: r.Page.Limit}}
	}, c.rpc.ListCommands, func(in *v1.ListCommandsResponse) (port.ListCommandsResponse, error) {
		out := port.ListCommandsResponse{Commands: make([]port.Command, 0, len(in.GetCommands())),
			Page: port.PageResponse{NextCursor: in.GetPage().GetNextCursor()}}
		for _, w := range in.GetCommands() {
			cmd, err := decCommand(w)
			if err != nil {
				return out, err
			}
			out.Commands = append(out.Commands, cmd)
		}
		return out, nil
	})
}

// PurgeTenantData — порт.
func (c *Client) PurgeTenantData(ctx context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.PurgeTenantDataRequest) *v1.PurgeTenantDataRequest {
		return &v1.PurgeTenantDataRequest{TenantId: grpcx.IDString(r.TenantID), DataRequestId: grpcx.IDString(r.DataRequestID)}
	}, c.rpc.PurgeTenantData, func(in *v1.PurgeTenantDataResponse) (port.PurgeTenantDataResponse, error) {
		return port.PurgeTenantDataResponse{DeletedCommands: in.GetDeletedCommands()}, nil
	})
}

func decConnectivity(in *v1.DeviceConnectivity) (port.DeviceConnectivity, error) {
	out := port.DeviceConnectivity{State: grpcin.States.Port(in.GetState()), Reason: grpcin.Reasons.Port(in.GetReason()),
		LastSeenAt: grpcx.Time(in.GetLastSeenAt()), ChangedAt: grpcx.Time(in.GetChangedAt()), TimeoutSec: in.GetTimeoutSec()}
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID},
		grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
	if err != nil {
		return out, err
	}
	if s := in.GetSiteId(); s != "" {
		out.SiteID, err = grpcx.ParseID(s)
	}
	return out, err
}

func decCommand(in *v1.Command) (port.Command, error) {
	out := port.Command{Kind: grpcin.Kinds.Port(in.GetKind()), State: grpcin.CommandStates.Port(in.GetState()),
		TelemetryIntervalSec: in.GetTelemetryIntervalSec(), FailureReason: in.GetFailureReason(),
		RequestedBy: grpcin.DecActor(in.GetRequestedBy()), CreatedAt: grpcx.Time(in.GetCreatedAt()),
		PublishedAt: grpcx.Time(in.GetPublishedAt()), AppliedAt: grpcx.Time(in.GetAppliedAt()),
		ExpiresAt: grpcx.Time(in.GetExpiresAt())}
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetCommandId(), Into: &out.ID},
		grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID})
	return out, err
}
