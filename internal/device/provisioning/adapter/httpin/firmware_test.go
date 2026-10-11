package httpin_test

import (
	"bytes"
	"context"
	"crypto/md5" // #nosec G501 -- имя сертификата в реестре, как у брокера
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/app/ota"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
)

// fakeFirmware — сервер OTA теста: одно предложение и один образ,
// запоминает отчёты.
type fakeFirmware struct {
	mu      sync.Mutex
	offer   *ota.Offer
	image   []byte
	err     error
	current []string
	reports []string
}

func (f *fakeFirmware) Check(_ context.Context, id uuid.UUID, current string) (ota.Offer, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.current = append(f.current, id.String()+"@"+current)
	if f.err != nil || f.offer == nil {
		return ota.Offer{}, false, f.err
	}
	return *f.offer, true, nil
}

func (f *fakeFirmware) Image(_ context.Context, _, releaseID uuid.UUID) (io.ReadCloser, domain.Release, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.offer == nil || f.offer.ReleaseID != releaseID {
		return nil, domain.Release{}, apperr.Wrap(apperr.NotFound, ota.ErrNoOffer)
	}
	return io.NopCloser(bytes.NewReader(f.image)), domain.Release{ID: releaseID, Size: len(f.image)}, nil
}

func (f *fakeFirmware) Report(_ context.Context, id, releaseID uuid.UUID, outcome domain.Outcome, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reports = append(f.reports, id.String()+" "+releaseID.String()+" "+string(outcome)+" "+reason)
	return f.err
}

// inUse — ответ CertificateInUse для сертификата cert.
func (e *endpoint) inUse(t *testing.T, cert tls.Certificate, known, allowed bool) {
	t.Helper()
	sum := md5.Sum(cert.Leaf.Raw) // #nosec G401 -- имя сертификата в реестре
	e.port.EXPECT().CertificateInUse(mock.Anything, port.CertificateInUseRequest{
		DeviceID: uuid.MustParse(cert.Leaf.Subject.CommonName), CertificateMD5: hex.EncodeToString(sum[:]),
	}).Return(port.CertificateInUseResponse{Known: known, Allowed: allowed, State: "ACTIVE"}, nil)
}

// request — запрос к точке входа с сертификатом cert; ответ — код,
// заголовки и тело.
func (e *endpoint) request(t *testing.T, cert tls.Certificate, method, path, body string) (int, http.Header, []byte) {
	t.Helper()
	tr := &http.Transport{TLSClientConfig: e.clientTLS(cert)}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), method, "https://"+e.addr+path, strings.NewReader(body))
	require.NoError(t, err)
	resp, err := (&http.Client{Transport: tr, Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тело прочитано
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, data
}

// FR-19b, US-307: устройство с операционным сертификатом проверяет
// обновление (идентичность — CN сертификата, версия — параметр),
// скачивает предложенный образ и сообщает результат.
func TestFirmware_CheckDownloadReport(t *testing.T) {
	e := start(t, "", "", nil)
	id := uuid.New()
	cert := e.pki.DeviceCert(t, id.String())
	e.inUse(t, cert, true, true)

	status, _, _ := e.request(t, cert, http.MethodGet, "/api/v1/devices/firmware/update?currentVersion=0.2.0", "")
	assert.Equal(t, http.StatusNoContent, status, "предложения нет")

	release := uuid.New()
	e.firmware.offer = &ota.Offer{ReleaseID: release, Version: "0.3.0", SecureVersion: 1, Size: 5, SHA256: strings.Repeat("a", 64)}
	e.firmware.image = []byte("image")
	status, _, body := e.request(t, cert, http.MethodGet, "/api/v1/devices/firmware/update?currentVersion=0.2.0", "")
	require.Equal(t, http.StatusOK, status, string(body))
	var offer map[string]any
	require.NoError(t, json.Unmarshal(body, &offer))
	assert.Equal(t, release.String(), offer["releaseId"])
	assert.Equal(t, "0.3.0", offer["version"])
	assert.InDelta(t, 1, offer["secureVersion"], 0)
	assert.Equal(t, "/api/v1/devices/firmware/"+release.String()+"/image", offer["imagePath"])
	assert.Equal(t, []string{id.String() + "@0.2.0", id.String() + "@0.2.0"}, e.firmware.current)

	path, ok := offer["imagePath"].(string)
	require.True(t, ok)
	status, hdr, body := e.request(t, cert, http.MethodGet, path, "")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "image", string(body))
	assert.Equal(t, "application/octet-stream", hdr.Get("Content-Type"))
	assert.Equal(t, "5", hdr.Get("Content-Length"))

	status, _, _ = e.request(t, cert, http.MethodGet, "/api/v1/devices/firmware/"+uuid.NewString()+"/image", "")
	assert.Equal(t, http.StatusNotFound, status, "не предложенный выпуск")

	status, _, _ = e.request(t, cert, http.MethodPost, "/api/v1/devices/firmware/report",
		`{"releaseId":"`+release.String()+`","outcome":"rolledBack","reason":"ESP_OTA_IMG_ABORTED"}`)
	assert.Equal(t, http.StatusNoContent, status)
	assert.Equal(t, []string{id.String() + " " + release.String() + " ROLLED_BACK ESP_OTA_IMG_ABORTED"}, e.firmware.reports)
	assert.Contains(t, e.limiter.taken(), "firmware:device:"+id.String(), "предел — на устройство")
}

// Заводской сертификат — не основание обновления (401); операционный,
// отозванный по реестру, — тоже 401 (FR-17b), хотя цепочка TLS
// действует.
func TestFirmware_Authentication(t *testing.T) {
	e := start(t, "", "", nil)
	status, _, _ := e.request(t, factoryCert(t, e.pki, uuid.New()), http.MethodGet,
		"/api/v1/devices/firmware/update?currentVersion=0.2.0", "")
	assert.Equal(t, http.StatusUnauthorized, status)

	revoked := e.pki.DeviceCert(t, uuid.NewString())
	e.inUse(t, revoked, true, false)
	status, _, _ = e.request(t, revoked, http.MethodGet, "/api/v1/devices/firmware/update?currentVersion=0.2.0", "")
	assert.Equal(t, http.StatusUnauthorized, status)

	// Сертификат вне реестра MD5 (до R1.1.6) — решает цепочка.
	legacy := e.pki.DeviceCert(t, uuid.NewString())
	e.inUse(t, legacy, false, false)
	status, _, _ = e.request(t, legacy, http.MethodGet, "/api/v1/devices/firmware/update?currentVersion=0.2.0", "")
	assert.Equal(t, http.StatusNoContent, status)
}

// Разбор запросов: версия обязательна (400), releaseId образа — UUID
// (400), отчёт — 400 на неразбираемое тело и 422 с указателями полей.
func TestFirmware_Validation(t *testing.T) {
	e := start(t, "", "", nil)
	cert := e.pki.DeviceCert(t, uuid.NewString())
	e.inUse(t, cert, true, true)
	for name, c := range map[string]struct {
		method, path, body string
		want               int
	}{
		"без версии":            {http.MethodGet, "/api/v1/devices/firmware/update", "", http.StatusBadRequest},
		"версия длиннее 64":     {http.MethodGet, "/api/v1/devices/firmware/update?currentVersion=" + strings.Repeat("9", 65), "", http.StatusBadRequest},
		"образ не по UUID":      {http.MethodGet, "/api/v1/devices/firmware/x/image", "", http.StatusBadRequest},
		"отчёт не JSON":         {http.MethodPost, "/api/v1/devices/firmware/report", "ok", http.StatusBadRequest},
		"неизвестный результат": {http.MethodPost, "/api/v1/devices/firmware/report", `{"releaseId":"` + uuid.NewString() + `","outcome":"done"}`, http.StatusUnprocessableEntity},
		"причина длиннее 200":   {http.MethodPost, "/api/v1/devices/firmware/report", `{"releaseId":"` + uuid.NewString() + `","outcome":"failed","reason":"` + strings.Repeat("x", 201) + `"}`, http.StatusUnprocessableEntity},
		"выпуск не UUID":        {http.MethodPost, "/api/v1/devices/firmware/report", `{"releaseId":"1","outcome":"failed"}`, http.StatusUnprocessableEntity},
	} {
		t.Run(name, func(t *testing.T) {
			status, _, _ := e.request(t, cert, c.method, c.path, c.body)
			assert.Equal(t, c.want, status)
		})
	}
	assert.Empty(t, e.firmware.reports, "неверный отчёт до сервера не доходит")
}

// Предел запросов прошивки на устройство исчерпан — 429.
func TestFirmware_RateLimit(t *testing.T) {
	e := start(t, "", "", nil)
	cert := e.pki.DeviceCert(t, uuid.NewString())
	e.inUse(t, cert, true, true)
	e.limiter.deny = true
	status, hdr, _ := e.request(t, cert, http.MethodGet, "/api/v1/devices/firmware/update?currentVersion=0.2.0", "")
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.NotEmpty(t, hdr.Get("Retry-After"))
	assert.Empty(t, e.firmware.current)
}
