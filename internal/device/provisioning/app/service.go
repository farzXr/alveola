package app

import (
	"context"
	"errors"
	"fmt"

	"alveola/internal/device/provisioning/app/pki"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
)

// HeartbeatIntervalSec — период признака живости устройства (FR-18a):
// фиксирован и от интервала показаний не зависит.
const HeartbeatIntervalSec = 30

// Service реализует входящий порт port.DeviceProvisioning внутри процесса
// (R0–R1; go-module-structure.md, раздел 2.1). На R2 тот же порт
// реализует gRPC-клиент.
type Service struct {
	issuer *pki.Issuer
	mqtt   string
}

var _ port.DeviceProvisioning = (*Service)(nil)

// New — выпуск issuer; mqttEndpoint — слушатель устройств брокера,
// который получает устройство в ответе (provisioning.mqtt_url).
func New(issuer *pki.Issuer, mqttEndpoint string) *Service {
	return &Service{issuer: issuer, mqtt: mqttEndpoint}
}

// Пояснения отказов для человека (apperr.Explained): различает их клиент по
// type, а не по тексту.
const (
	detailBlocked  = "Устройство заблокировано платформой: выпуск сертификата невозможен."
	detailDenied   = "Заводской сертификат устройства запрещён после компрометации."
	detailRebound  = "Устройство привязано к организации и уже получало сертификат: повторный выпуск — через сброс поддержкой."
	detailUnknown  = "Устройство с этим заводским сертификатом не зарегистрировано."
	detailCADown   = "Удостоверяющий центр недоступен, повторите запрос позже."
	csrPointer     = "/csr"
	errIssueFailed = "выпуск сертификата"
)

// IssueCertificate — port.DeviceProvisioning.
func (s *Service) IssueCertificate(ctx context.Context, req port.IssueCertificateRequest) (port.IssueCertificateResponse, error) {
	c, err := s.issuer.Issue(ctx, pki.IssueInput{
		CSR:                req.CSR,
		DeviceID:           req.DeviceID,
		SerialNumber:       req.SerialNumber,
		FactoryFingerprint: req.FactoryCertFingerprintSHA256,
	})
	if err != nil {
		return port.IssueCertificateResponse{}, kindOf(err)
	}
	id := c.DeviceID.String()
	return port.IssueCertificateResponse{
		DeviceID:                  c.DeviceID,
		OperationalCertificatePEM: c.PEM,
		MQTTEndpoint:              s.mqtt,
		ExpiresAt:                 c.ExpiresAt,
		TelemetryTopic:            "devices/" + id + "/telemetry",
		HeartbeatTopic:            "devices/" + id + "/heartbeat",
		CommandTopic:              "devices/" + id + "/commands",
		CommandAckTopic:           "devices/" + id + "/commands/ack",
		HeartbeatIntervalSec:      HeartbeatIntervalSec,
		CertificateSerialHex:      c.SerialHex,
	}, nil
}

// kindOf — вид ошибки на границе модуля (00-conventions.md, раздел 8).
func kindOf(err error) error {
	if e, ok := domain.IsCSRError(err); ok {
		return apperr.InvalidInput(apperr.Violation{Pointer: csrPointer, Detail: e.Detail, Code: e.Code})
	}
	switch {
	case errors.Is(err, domain.ErrDeviceUnknown):
		return apperr.Explained(apperr.Unauthenticated, err, detailUnknown)
	case errors.Is(err, domain.ErrDeviceBlocked):
		return apperr.Explained(apperr.Forbidden, err, detailBlocked)
	case errors.Is(err, domain.ErrFactoryDenied):
		return apperr.Explained(apperr.Forbidden, err, detailDenied)
	case errors.Is(err, domain.ErrRebootstrapBound):
		return apperr.Explained(apperr.Conflict, err, detailRebound)
	case errors.Is(err, pki.ErrCARejected):
		// Запрос прошёл проверки приложения, а центр его отверг: шаблон
		// центра и проверки приложения разошлись — дефект, а не вход.
		return apperr.Wrap(apperr.Internal, err)
	case errors.Is(err, pki.ErrCAUnavailable):
		return apperr.Explained(apperr.Unavailable, err, detailCADown)
	default:
		var ae *apperr.Error
		if errors.As(err, &ae) {
			return err
		}
		return apperr.Wrap(apperr.Internal, fmt.Errorf("%s: %w", errIssueFailed, err))
	}
}
