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

// Эталоны обмена прошивки с сервером OTA (R1.2.2): предложение, которое
// разбирает прошивка, и отчёт, который она отправляет, — ровно схемы
// FirmwareUpdate и FirmwareUpdateReport контракта.
func TestFirmwareGoldenOTA(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "..", "..", "firmware", "alveola-device", "components", "alveola_core", "test")
	decode := func(name string, v any) {
		raw, err := os.ReadFile(filepath.Clean(filepath.Join(dir, name)))
		require.NoError(t, err)
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		require.NoError(t, dec.Decode(v), name)
	}
	var offer api.FirmwareUpdate
	decode("golden_firmware_update.json", &offer)
	assert.Equal(t, "0.3.0", offer.Version)
	assert.Equal(t, "/api/v1/devices/firmware/"+offer.ReleaseId.String()+"/image", offer.ImagePath)
	assert.Len(t, offer.Sha256, 64)
	var report api.FirmwareUpdateReport
	decode("golden_firmware_report.json", &report)
	assert.True(t, report.Outcome.Valid())
	assert.Equal(t, offer.ReleaseId, report.ReleaseId)
}
