package domain_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/runtime/domain"
)

func golden(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(filepath.Join("..", "..", "..", "..", "firmware", "alveola-device", "components",
		"alveola_core", "test", name)))
	require.NoError(t, err)
	return bytes.TrimSpace(raw)
}

// Тело команды, которое публикует сервер, — байт в байт эталон, который
// разбирает прошивка (golden_command.json); подтверждение прошивки
// (golden_command_ack.json) разбирается сервером.
func TestCommand_FirmwareGolden(t *testing.T) {
	t.Parallel()
	id := uuid.MustParse("0192f0c4-7b1e-7c3a-9d2e-5f6a7b8c9d10")
	c := domain.Command{ID: id, Kind: domain.CommandSetTelemetryInterval, TelemetryIntervalSec: 60,
		ExpiresAt: time.UnixMilli(1790931600000)}
	msg, err := c.Message()
	require.NoError(t, err)
	assert.Equal(t, string(golden(t, "golden_command.json")), string(msg))

	device := uuid.New()
	got, ack, err := domain.ParseAck("devices/"+device.String()+"/commands/ack", golden(t, "golden_command_ack.json"))
	require.NoError(t, err)
	assert.Equal(t, device, got)
	assert.Equal(t, domain.CommandAck{CommandID: id, Status: domain.AckApplied, TelemetryIntervalSec: 60}, ack)
}

func TestValidateCommand(t *testing.T) {
	t.Parallel()
	require.NoError(t, domain.ValidateCommand(domain.CommandSetTelemetryInterval, 10))
	require.NoError(t, domain.ValidateCommand(domain.CommandSetTelemetryInterval, 3600))
	require.ErrorIs(t, domain.ValidateCommand(domain.CommandSetTelemetryInterval, 9), domain.ErrIntervalRange)
	require.ErrorIs(t, domain.ValidateCommand(domain.CommandSetTelemetryInterval, 3601), domain.ErrIntervalRange)
	require.ErrorIs(t, domain.ValidateCommand(domain.CommandReboot, 0), domain.ErrUnsupportedKind)
	require.ErrorIs(t, domain.ValidateCommand(domain.CommandRequestDiagnostics, 0), domain.ErrUnsupportedKind)
	require.ErrorIs(t, domain.ValidateCommand("X", 60), domain.ErrUnsupportedKind)
}

// Жизненный цикл: истечение ждущей (переданная — NOT_ACKNOWLEDGED),
// замена, подтверждение применения и отказа; закрытая команда
// подтверждением не меняется.
func TestCommand_Lifecycle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	c := domain.Command{State: domain.CommandAccepted, Kind: domain.CommandSetTelemetryInterval, TelemetryIntervalSec: 60,
		CreatedAt: now, ExpiresAt: now.Add(domain.CommandTTL)}
	_, changed := c.Expire(now.Add(time.Hour))
	assert.False(t, changed)
	exp, changed := c.Expire(now.Add(domain.CommandTTL))
	require.True(t, changed)
	assert.Equal(t, domain.CommandExpired, exp.State)
	assert.Empty(t, exp.FailureReason)
	pub := c
	pub.State = domain.CommandPublished
	exp, _ = pub.Expire(now.Add(25 * time.Hour))
	assert.Equal(t, domain.FailureNotAcknowledged, exp.FailureReason)

	sup := c.Supersede()
	assert.Equal(t, domain.CommandFailed, sup.State)
	assert.Equal(t, domain.FailureSuperseded, sup.FailureReason)

	applied, changed := pub.Apply(domain.CommandAck{Status: domain.AckApplied, TelemetryIntervalSec: 60}, now)
	require.True(t, changed)
	assert.Equal(t, domain.CommandApplied, applied.State)
	assert.Equal(t, now, applied.AppliedAt)
	_, changed = applied.Apply(domain.CommandAck{Status: domain.AckApplied}, now)
	assert.False(t, changed, "повтор подтверждения")
	failed, _ := c.Apply(domain.CommandAck{Status: domain.AckFailed, Error: "INTERVAL_RANGE"}, now)
	assert.Equal(t, domain.CommandFailed, failed.State)
	assert.Equal(t, "INTERVAL_RANGE", failed.FailureReason)
	assert.True(t, failed.AppliedAt.IsZero())
	_, changed = sup.Apply(domain.CommandAck{Status: domain.AckApplied}, now)
	assert.False(t, changed, "заменённая команда не оживает")
}

func TestParseAck_Rejects(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	ok := []byte(`{"command_id":"` + uuid.NewString() + `","status":"FAILED","error":"x"}`)
	for name, c := range map[string]struct {
		topic   string
		payload []byte
	}{
		"чужой топик":      {"devices/" + id + "/telemetry", ok},
		"не UUID":          {"devices/x/commands/ack", ok},
		"не JSON":          {"devices/" + id + "/commands/ack", []byte("ok")},
		"без команды":      {"devices/" + id + "/commands/ack", []byte(`{"status":"APPLIED"}`)},
		"неизвестный итог": {"devices/" + id + "/commands/ack", []byte(`{"command_id":"` + id + `","status":"DONE"}`)},
		"слишком длинное":  {"devices/" + id + "/commands/ack", bytes.Repeat([]byte(" "), 2000)},
	} {
		_, _, err := domain.ParseAck(c.topic, c.payload)
		assert.Error(t, err, name)
	}
	long, err := json.Marshal(map[string]string{"command_id": id, "status": "FAILED", "error": string(bytes.Repeat([]byte("я"), 300))})
	require.NoError(t, err)
	_, a, err := domain.ParseAck("devices/"+id+"/commands/ack", long)
	require.NoError(t, err)
	assert.Len(t, []rune(a.Error), 200, "код ошибки обрезается")
}
