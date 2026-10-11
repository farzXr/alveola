package httpin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"alveola/api"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
)

var errRotateIdentity = errors.New("httpin: CN операционного сертификата — не device_id")

// rotate — POST /devices/certificate/rotate (rotateDeviceCertificate,
// FR-17c, US-304; R1.1.6): новый операционный сертификат на новый ключ по
// действующему. Идентичность и серийный номер действующего сертификата —
// только из проверенного TLS-соединения (Peer: CN и серийный номер
// операционного сертификата), в теле — только запрос на сертификат
// (тело контракта: {csr}).
//
// Как и у первичного выпуска, Idempotency-Key обязателен и проверяется на
// формат, а повтор распознаётся по ключу запроса: тот же ключ при той же
// ротации получает тот же сертификат (10f/03, idempotencyRule).
func (s *server) rotate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := uuid.Parse(r.Header.Get("Idempotency-Key")); err != nil {
		s.opts.Problems.Write(w, r, apperr.Wrap(apperr.BadRequest, errIdempotency))
		return
	}
	var body struct {
		CSR []byte `json:"csr"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBootstrapBody+1))
	if err != nil || len(raw) > maxBootstrapBody || json.Unmarshal(raw, &body) != nil {
		s.opts.Problems.Write(w, r, apperr.Wrap(apperr.BadRequest, errBootstrapBody))
		return
	}
	if len(body.CSR) == 0 {
		s.opts.Problems.Write(w, r, apperr.InvalidInput(apperr.Violation{
			Pointer: "/csr", Detail: "запрос на сертификат обязателен", Code: "required"}))
		return
	}
	p, _ := PeerFromContext(ctx)
	deviceID, err := uuid.Parse(p.Certificate.Subject.CommonName)
	if err != nil {
		s.opts.Problems.Write(w, r, apperr.Wrap(apperr.Unauthenticated, errRotateIdentity))
		return
	}
	res, err := s.opts.Provisioning.RotateCertificate(ctx, port.RotateCertificateRequest{
		CSR:                         body.CSR,
		CurrentCertificateSerialHex: strings.ToLower(p.Certificate.SerialNumber.Text(16)),
		DeviceID:                    deviceID,
	})
	if err != nil {
		s.opts.Logger.WarnContext(ctx, "ротация сертификата отклонена", "device_id", deviceID,
			"kind", apperr.KindOf(err).String(), "err", err)
		s.opts.Problems.Write(w, r, err)
		return
	}
	c := res.Certificate
	s.opts.Logger.InfoContext(ctx, "операционный сертификат ротирован", "device_id", deviceID,
		"serial", c.CertificateSerialHex, "superseded", res.SupersededCertificateSerialHex,
		"supersede_deadline", res.SupersedeDeadline)
	ackTopic, heartbeat := c.CommandAckTopic, int(c.HeartbeatIntervalSec)
	out := api.DeviceBootstrapResponse{
		DeviceId:               c.DeviceID.String(),
		OperationalCertificate: c.OperationalCertificatePEM,
		ExpiresAt:              c.ExpiresAt,
		MqttEndpoint:           c.MQTTEndpoint,
		TelemetryTopic:         c.TelemetryTopic,
		HeartbeatTopic:         c.HeartbeatTopic,
		CommandTopic:           c.CommandTopic,
		CommandAckTopic:        &ackTopic,
		HeartbeatIntervalSec:   &heartbeat,
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(out) //nolint:errcheck // ответ записан; обрыв — повтор устройства
}
