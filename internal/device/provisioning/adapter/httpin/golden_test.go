package httpin_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/api"
)

// Эталон ответа выпуска, который разбирает прошивка (R1.1.7,
// firmware/alveola-device/components/alveola_core/test), — ровно схема
// DeviceBootstrapResponse контракта: лишнее поле или опечатка в имени
// уронит тест здесь, а не на плате.
func TestFirmwareGoldenBootstrapResponse(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "firmware", "alveola-device", "components",
		"alveola_core", "test", "golden_bootstrap_response.json"))
	require.NoError(t, err)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var resp api.DeviceBootstrapResponse
	require.NoError(t, dec.Decode(&resp))
	assert.NotEmpty(t, resp.DeviceId)
	assert.Contains(t, resp.OperationalCertificate, "-----BEGIN CERTIFICATE-----\n")
	assert.Equal(t, "mqtts://mqtt.alveola.ru:8883", resp.MqttEndpoint)
	assert.False(t, resp.ExpiresAt.IsZero())
	assert.Equal(t, "devices/"+resp.DeviceId+"/telemetry", resp.TelemetryTopic)
}
