package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"alveola/internal/device/provisioning/app/pki"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
)

// HeartbeatIntervalSec — период признака живости устройства (FR-18a):
// фиксирован и от интервала показаний не зависит.
const HeartbeatIntervalSec = 30

// Service реализует входящий порт port.DeviceProvisioning внутри процесса
// (R0–R1; go-module-structure.md, раздел 2.1). На R2 тот же порт
// реализует gRPC-клиент.
type Service struct {
	issuer  *pki.Issuer
	revoker *pki.Revoker
	rotator *pki.Rotator
	mqtt    string
	clock   clock.Clock

	// inUse — решения CertificateInUse на InUseCacheTTL: hook брокера
	// спрашивает о каждой публикации, а сертификат меняет состояние раз
	// в недели.
	mu    sync.Mutex
	inUse map[string]inUseEntry
}

type inUseEntry struct {
	res   port.CertificateInUseResponse
	until time.Time
}

// InUseCacheTTL — сколько решение о сертификате сессии не перечитывается
// из реестра. Отозванный сертификат hook отклоняет не позже чем через
// этот срок; немедленный отказ дают запрет идентификатора клиента и
// разрыв сессии (R1.1.5), поэтому кэш не ослабляет отзыв.
const InUseCacheTTL = 30 * time.Second

var _ port.DeviceProvisioning = (*Service)(nil)

// New — выпуск issuer, отзыв revoker и ротация rotator; mqttEndpoint —
// слушатель устройств брокера, который получает устройство в ответе
// (provisioning.mqtt_url).
func New(issuer *pki.Issuer, revoker *pki.Revoker, rotator *pki.Rotator, mqttEndpoint string, clk clock.Clock) *Service {
	if clk == nil {
		clk = clock.System{}
	}
	return &Service{issuer: issuer, revoker: revoker, rotator: rotator, mqtt: mqttEndpoint, clock: clk,
		inUse: map[string]inUseEntry{}}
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
	return s.response(c), nil
}

// response — ответ выпуска (первичного и ротации) для сертификата c.
func (s *Service) response(c domain.Certificate) port.IssueCertificateResponse {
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
	}
}

// Пояснения отказов ротации.
const (
	detailRotateInvalid = "Сертификат соединения отозван, истёк или неизвестен: ротация невозможна, нужен первичный выпуск."
	detailRotateEarly   = "До истечения сертификата больше 14 суток: ротация выполняется в последние 14 суток срока."
)

// RotateCertificate — port.DeviceProvisioning.
func (s *Service) RotateCertificate(ctx context.Context, req port.RotateCertificateRequest) (port.RotateCertificateResponse, error) {
	res, err := s.rotator.Rotate(ctx, pki.RotateInput{CSR: req.CSR, DeviceID: req.DeviceID, CurrentSerialHex: req.CurrentCertificateSerialHex})
	switch {
	case errors.Is(err, domain.ErrCurrentInvalid):
		return port.RotateCertificateResponse{}, apperr.Explained(apperr.Unauthenticated, err, detailRotateInvalid)
	case errors.Is(err, domain.ErrRotationTooEarly):
		return port.RotateCertificateResponse{}, apperr.Explained(apperr.Conflict, err, detailRotateEarly)
	case err != nil:
		return port.RotateCertificateResponse{}, kindOf(err)
	}
	return port.RotateCertificateResponse{
		Certificate:                    s.response(res.Certificate),
		SupersededCertificateSerialHex: res.Superseded.SerialHex,
		SupersededState:                string(res.Superseded.State),
		SupersedeDeadline:              res.Superseded.SupersedeDeadline,
	}, nil
}

// CertificateInUse — port.DeviceProvisioning. Решение кэшируется на
// InUseCacheTTL; неизвестный сертификат кэшируется тоже — чтобы
// устройства без MD5 в реестре не стоили запроса к базе на каждую
// публикацию.
func (s *Service) CertificateInUse(ctx context.Context, req port.CertificateInUseRequest) (port.CertificateInUseResponse, error) {
	key := req.DeviceID.String() + "/" + req.CertificateMD5
	now := s.clock.Now()
	s.mu.Lock()
	e, ok := s.inUse[key]
	s.mu.Unlock()
	if ok && now.Before(e.until) {
		return e.res, nil
	}
	c, found, err := s.rotator.Confirm(ctx, req.DeviceID, req.CertificateMD5)
	if err != nil {
		return port.CertificateInUseResponse{}, apperr.Wrap(apperr.Unavailable, err)
	}
	res := port.CertificateInUseResponse{Known: found}
	if found {
		res.State = string(c.State)
		res.Allowed = c.DeviceID == req.DeviceID && c.Usable(now)
	}
	s.mu.Lock()
	if len(s.inUse) > maxInUseEntries {
		// Простая граница памяти: таблица очищается целиком, следующий
		// запрос каждого устройства перечитает реестр.
		s.inUse = map[string]inUseEntry{}
	}
	s.inUse[key] = inUseEntry{res: res, until: now.Add(InUseCacheTTL)}
	s.mu.Unlock()
	return res, nil
}

// maxInUseEntries — предел записей кэша решений: устройства парка R1 с
// запасом (сессия устройства — одна запись).
const maxInUseEntries = 100_000

// RevokeCertificate — port.DeviceProvisioning.
func (s *Service) RevokeCertificate(ctx context.Context, req port.RevokeCertificateRequest) (port.RevokeCertificateResponse, error) {
	reason := domain.RevocationReason(req.Reason)
	if !reason.Valid() {
		return port.RevokeCertificateResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/reason", Detail: "неизвестная причина отзыва", Code: "invalid-value"})
	}
	if req.DeviceID == uuid.Nil {
		return port.RevokeCertificateResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/deviceId", Detail: "устройство обязательно", Code: "required"})
	}
	res, err := s.revoker.Revoke(ctx, pki.RevokeInput{DeviceID: req.DeviceID, SerialHex: req.CertificateSerialHex, Reason: reason,
		TenantID: req.TenantID, RequestedBy: req.RequestedByUserID})
	if errors.Is(err, domain.ErrUnknownCertificate) || errors.Is(err, domain.ErrDeviceNotInTenant) {
		return port.RevokeCertificateResponse{}, apperr.Wrap(apperr.NotFound, err)
	}
	if err != nil {
		var ae *apperr.Error
		if errors.As(err, &ae) {
			return port.RevokeCertificateResponse{}, err
		}
		// Центр, брокер или база недоступны: отзыв повторяется целиком.
		return port.RevokeCertificateResponse{}, apperr.Wrap(apperr.Unavailable, err)
	}
	return port.RevokeCertificateResponse{
		RevokedSerialsHex:       res.RevokedSerials,
		RevokedAt:               res.RevokedAt,
		ActiveSessionTerminated: res.SessionTerminated,
		ClientIDBanned:          res.ClientIDBanned,
		EffectiveAt:             res.EffectiveAt,
		FactoryCertDenylisted:   reason == domain.ReasonCompromised && len(res.RevokedSerials) > 0,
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

// GetCertificateStatus — port.DeviceProvisioning (консоль поддержки,
// FR-34a; R1.4.4): последний выпущенный сертификат устройства либо
// сертификат с серийным номером запроса. Срок истёк, а отметки EXPIRED в
// реестре ещё нет (задание отмечает раз в час) — EXPIRED: устройство с ним
// уже не подключится.
func (s *Service) GetCertificateStatus(ctx context.Context, req port.GetCertificateStatusRequest) (port.GetCertificateStatusResponse, error) {
	if req.DeviceID == uuid.Nil {
		return port.GetCertificateStatusResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/device_id", Detail: "устройство не задано", Code: "required"})
	}
	certs, err := s.issuer.Certificates(ctx, req.DeviceID)
	if err != nil {
		return port.GetCertificateStatusResponse{}, err
	}
	for _, c := range certs {
		if req.CertificateSerialHex != "" && !strings.EqualFold(c.SerialHex, req.CertificateSerialHex) {
			continue
		}
		state := c.State
		if (state == domain.StateIssued || state == domain.StateActive || state == domain.StatePendingSupersede) &&
			!s.clock.Now().Before(c.ExpiresAt) {
			state = domain.StateExpired
		}
		return port.GetCertificateStatusResponse{
			CertificateSerialHex: c.SerialHex, DeviceID: c.DeviceID, State: string(state),
			RevocationReason: string(c.RevocationReason), IssuedAt: c.IssuedAt, ExpiresAt: c.ExpiresAt, RevokedAt: c.RevokedAt,
		}, nil
	}
	return port.GetCertificateStatusResponse{}, apperr.Wrap(apperr.NotFound, errNoCertificate)
}

// errNoCertificate — у устройства нет сертификата (с этим номером).
var errNoCertificate = errors.New("provisioning: сертификата устройства нет")
