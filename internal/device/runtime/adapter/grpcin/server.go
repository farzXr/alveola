// Package grpcin — сервер alveola.deviceruntime.v1.DeviceRuntimeService
// поверх порта модуля (R2.5.4): запрос состояния связи (10h/09, Status
// Query API) и команды устройствам (10h/07). Вызывающие — Gateway и
// планировщик монолита.
package grpcin

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/grpc"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/deviceruntime/v1"
	"alveola/internal/device/runtime/port"
	"alveola/internal/platform/grpcx"
)

// Server — реализация контракта поверх порта.
type Server struct {
	v1.UnimplementedDeviceRuntimeServiceServer

	runtime port.DeviceRuntime
}

// New собирает сервер.
func New(runtime port.DeviceRuntime) *Server { return &Server{runtime: runtime} }

// Register регистрирует сервер в общем gRPC-сервере процесса.
func (s *Server) Register(r grpc.ServiceRegistrar) { v1.RegisterDeviceRuntimeServiceServer(r, s) }

// GetDeviceStatus — RPC.
func (s *Server) GetDeviceStatus(ctx context.Context, in *v1.GetDeviceStatusRequest) (*v1.GetDeviceStatusResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetDeviceStatusRequest) (port.GetDeviceStatusRequest, error) {
		var out port.GetDeviceStatusRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID})
		return out, err
	}, func(r port.GetDeviceStatusRequest) uuid.UUID { return r.TenantID }, s.runtime.GetDeviceStatus,
		func(r port.GetDeviceStatusResponse) *v1.GetDeviceStatusResponse {
			return &v1.GetDeviceStatusResponse{Connectivity: EncConnectivity(r.Connectivity)}
		})
}

// BatchGetDeviceStatus — RPC.
func (s *Server) BatchGetDeviceStatus(ctx context.Context, in *v1.BatchGetDeviceStatusRequest) (*v1.BatchGetDeviceStatusResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.BatchGetDeviceStatusRequest) (port.BatchGetDeviceStatusRequest, error) {
		out := port.BatchGetDeviceStatusRequest{DeviceIDs: make([]uuid.UUID, 0, len(in.GetDeviceIds()))}
		if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID}); err != nil {
			return out, err
		}
		for _, d := range in.GetDeviceIds() {
			id, err := grpcx.ParseID(d)
			if err != nil {
				return out, err
			}
			out.DeviceIDs = append(out.DeviceIDs, id)
		}
		return out, nil
	}, func(r port.BatchGetDeviceStatusRequest) uuid.UUID { return r.TenantID }, s.runtime.BatchGetDeviceStatus,
		func(r port.BatchGetDeviceStatusResponse) *v1.BatchGetDeviceStatusResponse {
			out := &v1.BatchGetDeviceStatusResponse{Items: make([]*v1.DeviceConnectivity, 0, len(r.Items))}
			for _, c := range r.Items {
				out.Items = append(out.Items, EncConnectivity(c))
			}
			return out
		})
}

// EnqueueCommand — RPC.
func (s *Server) EnqueueCommand(ctx context.Context, in *v1.EnqueueCommandRequest) (*v1.EnqueueCommandResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.EnqueueCommandRequest) (port.EnqueueCommandRequest, error) {
		out := port.EnqueueCommandRequest{Kind: Kinds.Port(in.GetKind()), TelemetryIntervalSec: in.GetTelemetryIntervalSec(),
			RequestedBy: DecActor(in.GetRequestedBy()), IdempotencyKey: in.GetIdempotencyKey()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID})
		return out, err
	}, func(r port.EnqueueCommandRequest) uuid.UUID { return r.TenantID }, s.runtime.EnqueueCommand,
		func(r port.EnqueueCommandResponse) *v1.EnqueueCommandResponse {
			return &v1.EnqueueCommandResponse{Command: EncCommand(r.Command)}
		})
}

// GetCommand — RPC.
func (s *Server) GetCommand(ctx context.Context, in *v1.GetCommandRequest) (*v1.GetCommandResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetCommandRequest) (port.GetCommandRequest, error) {
		var out port.GetCommandRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetCommandId(), Into: &out.CommandID})
		return out, err
	}, func(r port.GetCommandRequest) uuid.UUID { return r.TenantID }, s.runtime.GetCommand,
		func(r port.GetCommandResponse) *v1.GetCommandResponse {
			return &v1.GetCommandResponse{Command: EncCommand(r.Command)}
		})
}

// ListCommands — RPC. Отбор по состояниям в порту не поддерживается и
// не передаётся: Gateway его не задаёт.
func (s *Server) ListCommands(ctx context.Context, in *v1.ListCommandsRequest) (*v1.ListCommandsResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.ListCommandsRequest) (port.ListCommandsRequest, error) {
		out := port.ListCommandsRequest{Page: port.PageRequest{Cursor: in.GetPage().GetCursor(), Limit: in.GetPage().GetLimit()}}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID})
		return out, err
	}, func(r port.ListCommandsRequest) uuid.UUID { return r.TenantID }, s.runtime.ListCommands,
		func(r port.ListCommandsResponse) *v1.ListCommandsResponse {
			out := &v1.ListCommandsResponse{Commands: make([]*v1.Command, 0, len(r.Commands)),
				Page: &commonv1.PageResponse{NextCursor: r.Page.NextCursor}}
			for _, c := range r.Commands {
				out.Commands = append(out.Commands, EncCommand(c))
			}
			return out
		})
}

// PurgeTenantData — RPC.
func (s *Server) PurgeTenantData(ctx context.Context, in *v1.PurgeTenantDataRequest) (*v1.PurgeTenantDataResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.PurgeTenantDataRequest) (port.PurgeTenantDataRequest, error) {
		var out port.PurgeTenantDataRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDataRequestId(), Into: &out.DataRequestID})
		return out, err
	}, func(r port.PurgeTenantDataRequest) uuid.UUID { return r.TenantID }, s.runtime.PurgeTenantData,
		func(r port.PurgeTenantDataResponse) *v1.PurgeTenantDataResponse {
			return &v1.PurgeTenantDataResponse{DeletedCommands: r.DeletedCommands}
		})
}

// EncConnectivity — состояние связи в контракте (общее с клиентом).
func EncConnectivity(c port.DeviceConnectivity) *v1.DeviceConnectivity {
	return &v1.DeviceConnectivity{DeviceId: grpcx.IDString(c.DeviceID), TenantId: grpcx.IDString(c.TenantID),
		SiteId: grpcx.IDString(c.SiteID), State: States.Wire(c.State), Reason: Reasons.Wire(c.Reason),
		LastSeenAt: grpcx.Timestamp(c.LastSeenAt), ChangedAt: grpcx.Timestamp(c.ChangedAt), TimeoutSec: c.TimeoutSec}
}

// EncCommand — команда в контракте (общее с клиентом).
func EncCommand(c port.Command) *v1.Command {
	return &v1.Command{CommandId: grpcx.IDString(c.ID), TenantId: grpcx.IDString(c.TenantID),
		DeviceId: grpcx.IDString(c.DeviceID), Kind: Kinds.Wire(c.Kind), State: CommandStates.Wire(c.State),
		TelemetryIntervalSec: c.TelemetryIntervalSec, FailureReason: c.FailureReason,
		RequestedBy: EncActor(c.RequestedBy), CreatedAt: grpcx.Timestamp(c.CreatedAt),
		PublishedAt: grpcx.Timestamp(c.PublishedAt), AppliedAt: grpcx.Timestamp(c.AppliedAt),
		ExpiresAt: grpcx.Timestamp(c.ExpiresAt)}
}

// Типы инициатора команды в модуле (domain.Actor.Type).
const (
	actorUser     = "USER"
	actorOperator = "PLATFORM_OPERATOR"
	actorSystem   = "SYSTEM"
)

// EncActor — инициатор в контракте.
func EncActor(a port.Actor) *commonv1.Actor {
	switch a.Type {
	case actorUser:
		return &commonv1.Actor{Type: commonv1.ActorType_ACTOR_TYPE_USER, Id: &commonv1.Actor_UserId{UserId: a.ID}}
	case actorOperator:
		return &commonv1.Actor{Type: commonv1.ActorType_ACTOR_TYPE_PLATFORM_OPERATOR,
			Id: &commonv1.Actor_SupportOperatorId{SupportOperatorId: a.ID}}
	case actorSystem:
		return &commonv1.Actor{Type: commonv1.ActorType_ACTOR_TYPE_SYSTEM, Id: &commonv1.Actor_SystemJob{SystemJob: a.ID}}
	}
	return nil
}

// DecActor — инициатор в типах модуля.
func DecActor(a *commonv1.Actor) port.Actor {
	switch a.GetType() {
	case commonv1.ActorType_ACTOR_TYPE_USER:
		return port.Actor{Type: actorUser, ID: a.GetUserId()}
	case commonv1.ActorType_ACTOR_TYPE_PLATFORM_OPERATOR:
		return port.Actor{Type: actorOperator, ID: a.GetSupportOperatorId()}
	case commonv1.ActorType_ACTOR_TYPE_SYSTEM:
		return port.Actor{Type: actorSystem, ID: a.GetSystemJob()}
	case commonv1.ActorType_ACTOR_TYPE_UNSPECIFIED:
	}
	return port.Actor{}
}

// Перечисления контракта, общие с клиентом.
var (
	States = grpcx.NewEnum(map[port.ConnectivityState]v1.ConnectivityState{
		port.StateUnknown: v1.ConnectivityState_CONNECTIVITY_STATE_UNKNOWN,
		port.StateOnline:  v1.ConnectivityState_CONNECTIVITY_STATE_ONLINE,
		port.StateOffline: v1.ConnectivityState_CONNECTIVITY_STATE_OFFLINE,
	})
	Reasons = grpcx.NewEnum(map[port.StatusReason]v1.StatusReason{
		port.ReasonUnknown:                     v1.StatusReason_STATUS_REASON_UNSPECIFIED,
		port.ReasonHeartbeatTimeout:            v1.StatusReason_STATUS_REASON_HEARTBEAT_TIMEOUT,
		port.ReasonReconnect:                   v1.StatusReason_STATUS_REASON_RECONNECT,
		port.ReasonDeviceUnbound:               v1.StatusReason_STATUS_REASON_DEVICE_UNBOUND,
		port.ReasonCertificateRevoked:          v1.StatusReason_STATUS_REASON_CERTIFICATE_REVOKED,
		port.ReasonCleanDisconnect:             v1.StatusReason_STATUS_REASON_CLEAN_DISCONNECT,
		port.ReasonNotReturnedAfterMaintenance: v1.StatusReason_STATUS_REASON_NOT_RETURNED_AFTER_MAINTENANCE,
	})
	Kinds = grpcx.NewEnum(map[port.CommandKind]v1.CommandKind{
		port.CommandSetTelemetryInterval: v1.CommandKind_COMMAND_KIND_SET_TELEMETRY_INTERVAL,
		port.CommandRequestDiagnostics:   v1.CommandKind_COMMAND_KIND_REQUEST_DIAGNOSTICS,
		port.CommandReboot:               v1.CommandKind_COMMAND_KIND_REBOOT,
	})
	CommandStates = grpcx.NewEnum(map[port.CommandState]v1.CommandState{
		port.CommandAccepted:  v1.CommandState_COMMAND_STATE_ACCEPTED,
		port.CommandPublished: v1.CommandState_COMMAND_STATE_PUBLISHED,
		port.CommandApplied:   v1.CommandState_COMMAND_STATE_APPLIED,
		port.CommandFailed:    v1.CommandState_COMMAND_STATE_FAILED,
		port.CommandExpired:   v1.CommandState_COMMAND_STATE_EXPIRED,
	})
)
