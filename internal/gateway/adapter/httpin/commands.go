package httpin

import (
	"context"
	"errors"
	"math"
	"time"

	"alveola/api"
	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// commandKinds — вид команды контракта → порт Device Runtime.
var commandKinds = map[api.DeviceCommandRequestKind]runtimeport.CommandKind{
	api.DeviceCommandRequestKindSetTelemetryInterval: runtimeport.CommandSetTelemetryInterval,
	api.DeviceCommandRequestKindRequestDiagnostics:   runtimeport.CommandRequestDiagnostics,
	api.DeviceCommandRequestKindReboot:               runtimeport.CommandReboot,
}

var commandKindsOut = map[runtimeport.CommandKind]api.DeviceCommandKind{
	runtimeport.CommandSetTelemetryInterval: api.DeviceCommandKindSetTelemetryInterval,
	runtimeport.CommandRequestDiagnostics:   api.DeviceCommandKindRequestDiagnostics,
	runtimeport.CommandReboot:               api.DeviceCommandKindReboot,
}

var commandStates = map[runtimeport.CommandState]api.DeviceCommandState{
	runtimeport.CommandAccepted:  api.DeviceCommandStateAccepted,
	runtimeport.CommandPublished: api.DeviceCommandStatePublished,
	runtimeport.CommandApplied:   api.DeviceCommandStateApplied,
	runtimeport.CommandFailed:    api.DeviceCommandStateFailed,
	runtimeport.CommandExpired:   api.DeviceCommandStateExpired,
}

// CreateDeviceCommand — POST /organizations/{orgId}/devices/{deviceId}/commands
// (FR-19, US-309; x-required-permission device.manage): команда ставится в
// очередь, ответ 202 — «принята», а не «применена» (устройство может быть
// офлайн). Запрошенное значение интервала карточка устройства покажет
// сразу, подтверждённое — после подтверждения устройством.
func (s *Server) CreateDeviceCommand(ctx context.Context, req api.CreateDeviceCommandRequestObject) (api.CreateDeviceCommandResponseObject, error) {
	tc, id, err := s.authorizeDevice(ctx, req.DeviceId, authz.PermManage)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	kind, ok := commandKinds[req.Body.Kind]
	if !ok {
		return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/kind", Detail: "неизвестный вид команды", Code: "enum"})
	}
	in := runtimeport.EnqueueCommandRequest{
		TenantID: tc.TenantID, DeviceID: id, Kind: kind,
		RequestedBy:    runtimeport.Actor{Type: "USER", ID: tc.UserID.String()},
		IdempotencyKey: req.Params.IdempotencyKey.String(),
	}
	if kind == runtimeport.CommandSetTelemetryInterval {
		if req.Body.TelemetryIntervalSec == nil {
			return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/telemetryIntervalSec",
				Detail: "обязательно для setTelemetryInterval", Code: "required"})
		}
		// Число читается как float64 (api/overlay.yaml): 60.0 — законное
		// целое JSON Schema, 60.5 — нет.
		v := *req.Body.TelemetryIntervalSec
		if v != math.Trunc(v) || v < 10 || v > 3600 {
			return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/telemetryIntervalSec",
				Detail: "целое число секунд от 10 до 3600", Code: "out-of-range"})
		}
		in.TelemetryIntervalSec = int32(v)
	}
	resp, err := s.runtime.EnqueueCommand(ctx, in)
	if err != nil {
		return nil, err
	}
	location := BaseURL + "/organizations/" + tc.TenantID.String() + "/devices/" + id.String() + "/commands/" +
		resp.Command.ID.String()
	return api.CreateDeviceCommand202JSONResponse{Body: deviceCommand(resp.Command),
		Headers: api.CreateDeviceCommand202ResponseHeaders{Location: &location}}, nil
}

// GetDeviceCommand — GET …/devices/{deviceId}/commands/{commandId}
// (x-required-permission device.view). Команда другого устройства той же
// организации — 404, как чужая.
func (s *Server) GetDeviceCommand(ctx context.Context, req api.GetDeviceCommandRequestObject) (api.GetDeviceCommandResponseObject, error) {
	tc, id, err := s.authorizeDevice(ctx, req.DeviceId, authz.PermView)
	if err != nil {
		return nil, err
	}
	resp, err := s.runtime.GetCommand(ctx, runtimeport.GetCommandRequest{TenantID: tc.TenantID, CommandID: req.CommandId})
	if err != nil {
		return nil, err
	}
	if resp.Command.DeviceID != id {
		return nil, apperr.Wrap(apperr.NotFound, errCommandOfOtherDevice)
	}
	return api.GetDeviceCommand200JSONResponse(deviceCommand(resp.Command)), nil
}

// ListDeviceCommands — GET …/devices/{deviceId}/commands
// (x-required-permission device.view): команды устройства, новые первыми.
func (s *Server) ListDeviceCommands(ctx context.Context, req api.ListDeviceCommandsRequestObject) (api.ListDeviceCommandsResponseObject, error) {
	tc, id, err := s.authorizeDevice(ctx, req.DeviceId, authz.PermView)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	resp, err := s.runtime.ListCommands(ctx, runtimeport.ListCommandsRequest{
		TenantID: tc.TenantID, DeviceID: id, Page: runtimeport.PageRequest{Cursor: p.Cursor, Limit: p.Limit},
	})
	if err != nil {
		return nil, err
	}
	out := api.DeviceCommandList{Items: make([]api.DeviceCommand, 0, len(resp.Commands)), NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, c := range resp.Commands {
		out.Items = append(out.Items, deviceCommand(c))
	}
	return api.ListDeviceCommands200JSONResponse(out), nil
}

var errCommandOfOtherDevice = errors.New("httpin: команда другого устройства")

// deviceCommand — команда в типах контракта (схема DeviceCommand):
// полезная нагрузка — запрошенное значение (payload.telemetryIntervalSec).
func deviceCommand(c runtimeport.Command) api.DeviceCommand {
	out := api.DeviceCommand{
		CommandId: c.ID,
		DeviceId:  c.DeviceID,
		Kind:      commandKindsOut[c.Kind],
		State:     commandStates[c.State],
		CreatedAt: c.CreatedAt.UTC().Truncate(time.Millisecond),
	}
	if c.Kind == runtimeport.CommandSetTelemetryInterval {
		payload := map[string]any{"telemetryIntervalSec": c.TelemetryIntervalSec}
		out.Payload = &payload
	}
	if c.FailureReason != "" {
		reason := c.FailureReason
		out.FailureReason = &reason
	}
	out.PublishedAt = commandTime(c.PublishedAt)
	out.AppliedAt = commandTime(c.AppliedAt)
	out.ExpiresAt = commandTime(c.ExpiresAt)
	return out
}

// commandTime — момент команды в контракте с точностью до миллисекунд;
// нулевой — null.
func commandTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC().Truncate(time.Millisecond)
	return &u
}
