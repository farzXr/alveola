package httpin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/google/uuid"

	"alveola/api"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
)

// maxBootstrapBody — тело запроса: запрос на сертификат RSA-3072 в PEM,
// закодированный base64, — около 2 КБ; 64 КБ — с запасом.
const maxBootstrapBody = 64 << 10

var (
	errBootstrapBody = errors.New("httpin: тело запроса bootstrap не разбирается")
	errIdempotency   = errors.New("httpin: Idempotency-Key обязателен и должен быть UUID")
)

// bootstrap — POST /devices/bootstrap (bootstrapDevice, FR-13; US-301):
// операционный сертификат по запросу на сертификат устройства. Идентичность
// устройства — только из заводского сертификата соединения (Peer, M-16);
// в теле — только запрос на сертификат (DeviceBootstrapRequest).
//
// Заголовок Idempotency-Key обязателен по контракту и проверяется на
// формат, но повтор распознаётся не по нему, а по ключу запроса: тот же
// ключ устройства получает тот же действующий сертификат (domain.Decide),
// даже если устройство после перезагрузки сформировало новый
// Idempotency-Key. Реестр сертификатов — постоянное хранилище, а не
// кэш ответов на 24 часа.
func (s *server) bootstrap(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := uuid.Parse(r.Header.Get("Idempotency-Key")); err != nil {
		s.opts.Problems.Write(w, r, apperr.Wrap(apperr.BadRequest, errIdempotency))
		return
	}
	var body api.DeviceBootstrapRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBootstrapBody+1))
	if err != nil || len(raw) > maxBootstrapBody || json.Unmarshal(raw, &body) != nil {
		s.opts.Problems.Write(w, r, apperr.Wrap(apperr.BadRequest, errBootstrapBody))
		return
	}
	if len(body.Csr) == 0 {
		s.opts.Problems.Write(w, r, apperr.InvalidInput(apperr.Violation{
			Pointer: "/csr", Detail: "запрос на сертификат обязателен", Code: "required"}))
		return
	}
	p, _ := PeerFromContext(ctx)
	res, err := s.opts.Provisioning.IssueCertificate(ctx, port.IssueCertificateRequest{
		CSR:                          body.Csr,
		FactoryCertFingerprintSHA256: p.Identity.FactoryFingerprint,
		DeviceID:                     p.Identity.DeviceID,
		SerialNumber:                 p.Identity.SerialNumber,
	})
	if err != nil {
		s.opts.Logger.WarnContext(ctx, "выпуск сертификата отклонён", "device_id", p.Identity.DeviceID,
			"kind", apperr.KindOf(err).String(), "err", err)
		s.opts.Problems.Write(w, r, err)
		return
	}
	s.opts.Logger.InfoContext(ctx, "операционный сертификат выпущен", "device_id", res.DeviceID,
		"serial", res.CertificateSerialHex, "expires_at", res.ExpiresAt)
	ackTopic, heartbeat := res.CommandAckTopic, int(res.HeartbeatIntervalSec)
	out := api.DeviceBootstrapResponse{
		DeviceId:               res.DeviceID.String(),
		OperationalCertificate: res.OperationalCertificatePEM,
		ExpiresAt:              res.ExpiresAt,
		MqttEndpoint:           res.MQTTEndpoint,
		TelemetryTopic:         res.TelemetryTopic,
		HeartbeatTopic:         res.HeartbeatTopic,
		CommandTopic:           res.CommandTopic,
		CommandAckTopic:        &ackTopic,
		HeartbeatIntervalSec:   &heartbeat,
	}
	w.Header().Set("Content-Type", "application/json")
	// Ответ с сертификатом не кэшируется промежуточными узлами.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(out) //nolint:errcheck // ответ записан; обрыв соединения — забота устройства
}
