//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

// setFirmwareEnv включает сервер OTA (R1.2.1): бакет хранилища теста и
// открытый ключ подписи выпусков теста; возвращает каталог для образов.
func setFirmwareEnv(t *testing.T) string {
	t.Helper()
	s := testkit.ObjectStore(t)
	t.Setenv("ALVEOLA_OBJECTSTORE__ENDPOINT", s.Endpoint)
	t.Setenv("ALVEOLA_OBJECTSTORE__ACCESS_KEY", s.AccessKey)
	t.Setenv("ALVEOLA_OBJECTSTORE__SECRET_KEY", s.SecretKey)
	t.Setenv("ALVEOLA_OBJECTSTORE__TLS", "false")
	t.Setenv("ALVEOLA_FIRMWARE__BUCKET", s.Bucket)
	dir := t.TempDir()
	keys := filepath.Join(dir, "signing-keys.pem")
	require.NoError(t, os.WriteFile(keys, testkit.FirmwarePublicPEM(t, testkit.FirmwareSigningKey(t, 0),
		testkit.FirmwareSigningKey(t, 1)), 0o600))
	t.Setenv("ALVEOLA_FIRMWARE__SIGNING_KEYS_FILE", keys)
	return dir
}

// writeImage — подписанный основным ключом теста образ версии v в файле.
func writeImage(t *testing.T, dir, v string, sv uint32) string {
	t.Helper()
	img := testkit.SignFirmware(t, testkit.FirmwareImage{Version: v, SecureVersion: sv}.Build(), testkit.FirmwareSigningKey(t, 0))
	path := filepath.Join(dir, v+".bin")
	require.NoError(t, os.WriteFile(path, img, 0o600))
	return path
}

// deviceRequest — запрос устройства к точке входа с операционным
// сертификатом cert.
func deviceRequest(t *testing.T, addr, method, path string, cert tls.Certificate, body string) (int, []byte) {
	t.Helper()
	cfg := &tls.Config{RootCAs: testkit.PKI(t).ServerPool(), ServerName: "localhost", MinVersion: tls.VersionTLS12,
		Certificates: []tls.Certificate{cert}}
	tr := &http.Transport{TLSClientConfig: cfg}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), method, "https://"+addr+path, strings.NewReader(body))
	require.NoError(t, err)
	resp, err := (&http.Client{Transport: tr, Timeout: 30 * time.Second}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тест
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, data
}

// cli выполняет служебную подкоманду и возвращает её вывод.
func cli(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(context.Background(), args, &out)
	return out.String(), err
}

// US-307 (сторона сервера), FR-19b, TC-FR19b-02 сквозь serve, хранилище
// S3 и точку входа устройств: ответственный за выпуск публикует
// подписанный образ подкомандой (более ранняя версия отклоняется) и
// начинает выкат на устройство-образец; устройство с операционным
// сертификатом (первичный выпуск по заводскому, R1.1.3) проверяет
// обновление, скачивает образ (контрольная сумма сходится) и сообщает
// успех; сводка выката это показывает.
func TestServe_US307_FirmwareUpdate(t *testing.T) {
	dir := setFirmwareEnv(t)
	_, deviceAddr := startAppWithDevices(t)
	p := testkit.PKI(t)

	codes := importBatch(t, "R121-"+uuid.NewString()[:8])
	serial, deviceID := codes[0][0], uuid.MustParse(codes[0][1])
	op, err := sim.Bootstrap(t.Context(), sim.BootstrapConfig{URL: "https://" + deviceAddr, ServerName: "localhost",
		Roots: p.ServerPool(), Factory: factoryTLS(t, deviceID, serial), BrokerServerName: "localhost"})
	require.NoError(t, err)

	out, err := cli(t, "firmware", "publish", "--file", writeImage(t, dir, "0.3.0", 1))
	require.NoError(t, err)
	assert.Contains(t, out, "version: 0.3.0")
	_, err = cli(t, "firmware", "publish", "--file", writeImage(t, dir, "0.2.5", 1))
	require.Error(t, err, "более ранняя версия не публикуется")
	assert.Contains(t, err.Error(), "версия образа не выше опубликованной")

	status, _ := deviceRequest(t, deviceAddr, http.MethodGet, "/api/v1/devices/firmware/update?currentVersion=0.2.0",
		op.Certificate, "")
	assert.Equal(t, http.StatusNoContent, status, "выката нет")

	out, err = cli(t, "firmware", "rollout", "start", "--version", "0.3.0", "--devices", deviceID.String())
	require.NoError(t, err)
	assert.Contains(t, out, "state: RUNNING")

	status, body := deviceRequest(t, deviceAddr, http.MethodGet, "/api/v1/devices/firmware/update?currentVersion=0.2.0",
		op.Certificate, "")
	require.Equal(t, http.StatusOK, status, string(body))
	var offer struct {
		ReleaseID string `json:"releaseId"`
		Version   string `json:"version"`
		SHA256    string `json:"sha256"`
		SizeBytes int    `json:"sizeBytes"`
		ImagePath string `json:"imagePath"`
	}
	require.NoError(t, json.Unmarshal(body, &offer))
	assert.Equal(t, "0.3.0", offer.Version)

	status, img := deviceRequest(t, deviceAddr, http.MethodGet, offer.ImagePath, op.Certificate, "")
	require.Equal(t, http.StatusOK, status)
	sum := sha256.Sum256(img)
	assert.Equal(t, offer.SHA256, hex.EncodeToString(sum[:]), "образ сходится с предложением")
	assert.Len(t, img, offer.SizeBytes)

	status, _ = deviceRequest(t, deviceAddr, http.MethodPost, "/api/v1/devices/firmware/report", op.Certificate,
		`{"releaseId":"`+offer.ReleaseID+`","outcome":"succeeded"}`)
	assert.Equal(t, http.StatusNoContent, status)

	out, err = cli(t, "firmware", "rollout", "status")
	require.NoError(t, err)
	assert.Contains(t, out, "devices.SUCCEEDED: 1")
	assert.Contains(t, out, "group: 1")
	out, err = cli(t, "firmware", "releases")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, "0.3.0\tsecure_version=1"), out)
}
