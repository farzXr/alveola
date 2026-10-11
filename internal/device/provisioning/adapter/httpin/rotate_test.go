package httpin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
)

// rotated — успешный ответ порта ротации.
func rotated(req port.RotateCertificateRequest) port.RotateCertificateResponse {
	c := issued(port.IssueCertificateRequest{DeviceID: req.DeviceID})
	c.CertificateSerialHex = "cd"
	return port.RotateCertificateResponse{Certificate: c, SupersededCertificateSerialHex: req.CurrentCertificateSerialHex,
		SupersededState: "PENDING_SUPERSEDE", SupersedeDeadline: time.Now().Add(72 * time.Hour)}
}

// FR-17c, 10f/03 (RotateInput): идентичность и серийный номер текущего
// сертификата — только из проверенного операционного сертификата
// соединения; в теле — только запрос на сертификат. Ответ — схема
// DeviceBootstrapResponse.
func TestRotate_IdentityFromCertificate(t *testing.T) {
	e := start(t, "", "", nil)
	id := uuid.New()
	operational := e.pki.DeviceCert(t, id.String())
	serial := strings.ToLower(operational.Leaf.SerialNumber.Text(16))
	e.port.EXPECT().RotateCertificate(mock.Anything, mock.MatchedBy(func(req port.RotateCertificateRequest) bool {
		return req.DeviceID == id && req.CurrentCertificateSerialHex == serial &&
			string(req.CSR) == "-----BEGIN CERTIFICATE REQUEST-----"
	})).RunAndReturn(func(_ context.Context, req port.RotateCertificateRequest) (port.RotateCertificateResponse, error) {
		return rotated(req), nil
	}).Once()

	body, status := e.jsonAt(t, operational, rotate, bootstrapBody, uuid.NewString())
	require.Equal(t, http.StatusOK, status, body)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &out))
	assert.Equal(t, id.String(), out["deviceId"])
	assert.Equal(t, "PEM", out["operationalCertificate"])
	assert.Equal(t, "mqtts://mqtt.example:8883", out["mqttEndpoint"])
	assert.Equal(t, []string{"rotate:device:" + id.String()}, e.limiter.taken(), "предел — на устройство")
}

// Разбор запроса ротации — как у первичного выпуска: 400 без ключа и с
// неразбираемым телом, 422 без запроса на сертификат; порт не вызывается.
func TestRotate_RequestValidation(t *testing.T) {
	e := start(t, "", "", nil)
	operational := e.pki.DeviceCert(t, uuid.NewString())
	for name, c := range map[string]struct {
		body, key string
		want      int
	}{
		"без Idempotency-Key":       {bootstrapBody, "", http.StatusBadRequest},
		"тело не JSON":              {"csr", uuid.NewString(), http.StatusBadRequest},
		"без запроса на сертификат": {`{}`, uuid.NewString(), http.StatusUnprocessableEntity},
	} {
		t.Run(name, func(t *testing.T) {
			_, status := e.jsonAt(t, operational, rotate, c.body, c.key)
			assert.Equal(t, c.want, status)
		})
	}
	// CN операционного сертификата не UUID — 401.
	_, status := e.jsonAt(t, e.pki.DeviceCert(t, "not-a-device"), rotate, bootstrapBody, uuid.NewString())
	assert.Equal(t, http.StatusUnauthorized, status)
}

// Отказы порта ротации — по виду apperr: 401 (отозван, истёк), 403
// (заблокировано), 409 (раньше окна), 422 (ключ уже был), 503.
func TestRotate_PortErrors(t *testing.T) {
	e := start(t, "", "", nil)
	operational := e.pki.DeviceCert(t, uuid.NewString())
	for _, kind := range []apperr.Kind{apperr.Unauthenticated, apperr.Forbidden, apperr.Conflict, apperr.Invalid,
		apperr.Unavailable} {
		t.Run(kind.String(), func(t *testing.T) {
			e.port.EXPECT().RotateCertificate(mock.Anything, mock.Anything).
				Return(port.RotateCertificateResponse{}, apperr.New(kind, "отказ")).Once()
			_, status := e.jsonAt(t, operational, rotate, bootstrapBody, uuid.NewString())
			assert.Equal(t, kind.HTTPStatus(), status)
		})
	}
}

// Предел ротации на устройство исчерпан — 429 с Retry-After, порт не
// вызывается.
func TestRotate_RateLimit(t *testing.T) {
	e := start(t, "", "", nil)
	e.limiter.deny = true
	resp, err := e.post(t, e.clientTLS(e.pki.DeviceCert(t, uuid.NewString())), rotate, nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	assert.NotEmpty(t, resp.Header.Get("Retry-After"))
}
