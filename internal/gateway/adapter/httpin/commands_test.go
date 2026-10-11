package httpin_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// US-309, FR-19 (Gateway): Admin ставит команду смены интервала — 202
// «принята» с Location; в порт уходят организация и пользователь из
// токена, интервал и ключ идемпотентности; ответ — схема DeviceCommand.
func TestCreateDeviceCommand_Accepted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgAdmin)
	tenant, user, device, cmd := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	created := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil)
	e.runtime.EXPECT().EnqueueCommand(mock.Anything, mock.MatchedBy(func(r runtimeport.EnqueueCommandRequest) bool {
		return r.TenantID == tenant && r.DeviceID == device && r.Kind == runtimeport.CommandSetTelemetryInterval &&
			r.TelemetryIntervalSec == 60 && r.RequestedBy == runtimeport.Actor{Type: "USER", ID: user.String()} &&
			r.IdempotencyKey != ""
	})).Return(runtimeport.EnqueueCommandResponse{Command: runtimeport.Command{ID: cmd, TenantID: tenant, DeviceID: device,
		Kind: runtimeport.CommandSetTelemetryInterval, State: runtimeport.CommandAccepted, TelemetryIntervalSec: 60,
		CreatedAt: created, ExpiresAt: created.Add(24 * time.Hour)}}, nil).Once()
	path := "/api/v1/organizations/" + tenant.String() + "/devices/" + device.String() + "/commands"
	status, hdr, body := e.do(t, http.MethodPost, path, e.idp.Token(t, user, tenant), `{"kind":"setTelemetryInterval","telemetryIntervalSec":60}`)
	require.Equal(t, http.StatusAccepted, status, string(body))
	assert.Equal(t, path+"/"+cmd.String(), hdr.Get("Location"))
	assert.JSONEq(t, `{"commandId":"`+cmd.String()+`","deviceId":"`+device.String()+`","kind":"setTelemetryInterval",
		"state":"accepted","payload":{"telemetryIntervalSec":60},"createdAt":"2026-10-05T09:00:00Z",
		"expiresAt":"2026-10-06T09:00:00Z"}`, string(body))
}

// Разбор постановки: интервал обязателен и в 10–3600 с (422 с
// указателем); вид без исполнителя — 422 от порта; наблюдатель — 403;
// чужое устройство — 404.
func TestCreateDeviceCommand_Rejected(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, user, device, foreign := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.role(authz.OrgAdmin)
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil)
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(foreign)).Return(authz.Placement{}, false, nil)
	e.runtime.EXPECT().EnqueueCommand(mock.Anything, mock.MatchedBy(func(r runtimeport.EnqueueCommandRequest) bool {
		return r.Kind == runtimeport.CommandReboot
	})).Return(runtimeport.EnqueueCommandResponse{}, apperr.InvalidInput(apperr.Violation{Pointer: "/kind", Code: "unsupported"})).Once()
	token := e.idp.Token(t, user, tenant)
	path := "/api/v1/organizations/" + tenant.String() + "/devices/"
	for name, c := range map[string]struct {
		device  uuid.UUID
		body    string
		status  int
		pointer string
	}{
		"без интервала":       {device, `{"kind":"setTelemetryInterval"}`, http.StatusUnprocessableEntity, "/telemetryIntervalSec"},
		"интервал меньше 10":  {device, `{"kind":"setTelemetryInterval","telemetryIntervalSec":5}`, http.StatusUnprocessableEntity, "/telemetryIntervalSec"},
		"вид без исполнителя": {device, `{"kind":"reboot"}`, http.StatusUnprocessableEntity, "/kind"},
		"чужое устройство":    {foreign, `{"kind":"setTelemetryInterval","telemetryIntervalSec":60}`, http.StatusNotFound, ""},
	} {
		status, _, body := e.do(t, http.MethodPost, path+c.device.String()+"/commands", token, c.body)
		assert.Equal(t, c.status, status, "%s: %s", name, body)
		if c.pointer != "" {
			assert.Contains(t, string(body), c.pointer, name)
		}
	}

	viewer := newEnv(t)
	viewer.role(authz.OrgViewer)
	viewer.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil)
	status, _, _ := viewer.do(t, http.MethodPost, path+device.String()+"/commands", viewer.idp.Token(t, user, tenant),
		`{"kind":"setTelemetryInterval","telemetryIntervalSec":60}`)
	assert.Equal(t, http.StatusForbidden, status, "наблюдатель не меняет режим устройства")
}

// Команда и перечень (device.view): применённая — с подтверждённым
// значением и моментами; команда другого устройства той же организации —
// 404; перечень — новые первыми, курсор следующей страницы.
func TestGetAndListDeviceCommands(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, device, other, cmd := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	applied := runtimeport.Command{ID: cmd, TenantID: tenant, DeviceID: device, Kind: runtimeport.CommandSetTelemetryInterval,
		State: runtimeport.CommandApplied, TelemetryIntervalSec: 60, CreatedAt: at, PublishedAt: at.Add(time.Second),
		AppliedAt: at.Add(2 * time.Second), ExpiresAt: at.Add(24 * time.Hour)}
	e.located.EXPECT().Locate(mock.Anything, tenant, mock.Anything).Return(authz.Placement{}, true, nil)
	e.runtime.EXPECT().GetCommand(mock.Anything, runtimeport.GetCommandRequest{TenantID: tenant, CommandID: cmd}).
		Return(runtimeport.GetCommandResponse{Command: applied}, nil).Twice()
	token := e.idp.Token(t, user, tenant)
	base := "/api/v1/organizations/" + tenant.String() + "/devices/"
	status, _, body := e.get(t, base+device.String()+"/commands/"+cmd.String(), token)
	require.Equal(t, http.StatusOK, status, string(body))
	var got map[string]any
	require.NoError(t, json.Unmarshal(body, &got))
	assert.Equal(t, "applied", got["state"])
	assert.Equal(t, "2026-10-05T09:00:02Z", got["appliedAt"])
	status, _, _ = e.get(t, base+other.String()+"/commands/"+cmd.String(), token)
	assert.Equal(t, http.StatusNotFound, status, "команда другого устройства")

	e.runtime.EXPECT().ListCommands(mock.Anything, runtimeport.ListCommandsRequest{TenantID: tenant, DeviceID: device,
		Page: runtimeport.PageRequest{Limit: 1}}).Return(runtimeport.ListCommandsResponse{Commands: []runtimeport.Command{applied},
		Page: runtimeport.PageResponse{NextCursor: cmd.String()}}, nil).Once()
	status, _, body = e.get(t, base+device.String()+"/commands?limit=1", token)
	require.Equal(t, http.StatusOK, status, string(body))
	var list struct {
		Items      []map[string]any `json:"items"`
		NextCursor string           `json:"nextCursor"`
	}
	require.NoError(t, json.Unmarshal(body, &list))
	require.Len(t, list.Items, 1)
	assert.Equal(t, cmd.String(), list.NextCursor)
}
