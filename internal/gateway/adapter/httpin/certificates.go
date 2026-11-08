package httpin

import (
	"context"
	"errors"

	"alveola/api"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// CertificateRevoker — отзыв сертификата по запросу организации: из
// порта Device Provisioning Gateway нужен только он (R1.6.2, R2.5.5).
type CertificateRevoker interface {
	RevokeCertificate(ctx context.Context, req provisioningport.RevokeCertificateRequest) (provisioningport.RevokeCertificateResponse, error)
}

// errNoProvisioning — модуль выпуска сертификатов не подключён
// (provisioning.addr пуст): отзывать нечем.
var errNoProvisioning = errors.New("httpin: модуль выпуска сертификатов устройств не подключён")

// revocationReasons — причина отзыва контракта → RevocationReason модуля
// выпуска. superseded пользователю недоступна (плановая ротация).
var revocationReasons = map[api.RevokeDeviceCertificateByReasonJSONBodyReason]string{
	api.RevokeDeviceCertificateByReasonJSONBodyReasonCompromised:    "COMPROMISED",
	api.RevokeDeviceCertificateByReasonJSONBodyReasonLost:           "LOST",
	api.RevokeDeviceCertificateByReasonJSONBodyReasonDecommissioned: "DECOMMISSIONED",
}

// RevokeDeviceCertificateByReason — POST
// /organizations/{orgId}/devices/{deviceId}/certificate/revoke: отзыв всех
// действующих сертификатов устройства организацией с причиной (FR-17a,
// BR-9; x-required-permission device.manage — Owner и Admin организации,
// Admin площадки устройства; R1.6.2). Четыре шага отзыва (список отзыва,
// публикация брокеру, запрет идентификатора клиента, разрыв сессии)
// выполняет модуль выпуска синхронно — ответ называет отозванные
// сертификаты и момент, с которого отзыв действует (NFR-SEC-5). В той же
// транзакции, что отметка отзыва, публикуется device.certificate.revoked:
// Device Runtime переводит устройство в OFFLINE с причиной
// CERTIFICATE_REVOKED, и Monitoring & Rules закрывает его открытые тревоги
// (FR-22e); причина compromised вдобавок блокирует устройство — оно
// покидает организацию (T-18c). Повтор (отзывать уже нечего) — 200 с
// пустым перечнем. Чужое и несуществующее устройство — один ответ 404;
// причина вне перечня — 422.
func (s *Server) RevokeDeviceCertificateByReason(ctx context.Context,
	req api.RevokeDeviceCertificateByReasonRequestObject) (api.RevokeDeviceCertificateByReasonResponseObject, error) {
	tc, id, err := s.authorizeDevice(ctx, req.DeviceId, authz.PermManage)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	reason, ok := revocationReasons[req.Body.Reason]
	if !ok {
		return nil, apperr.InvalidInput(apperr.Violation{
			Pointer: "/reason", Detail: "причина отзыва — compromised, lost или decommissioned", Code: "invalid-value",
		})
	}
	if s.provisioning == nil {
		return nil, apperr.Wrap(apperr.Unavailable, errNoProvisioning)
	}
	resp, err := s.provisioning.RevokeCertificate(ctx, provisioningport.RevokeCertificateRequest{
		DeviceID: id, Reason: reason, TenantID: tc.TenantID, RequestedByUserID: tc.UserID,
	})
	if err != nil {
		return nil, err
	}
	serials := resp.RevokedSerialsHex
	if serials == nil {
		serials = []string{}
	}
	terminated := resp.ActiveSessionTerminated
	return api.RevokeDeviceCertificateByReason200JSONResponse{
		DeviceId: id.String(), RevokedSerials: serials, RevokedAt: resp.RevokedAt, EffectiveAt: resp.EffectiveAt,
		ActiveSessionTerminated: &terminated,
	}, nil
}
