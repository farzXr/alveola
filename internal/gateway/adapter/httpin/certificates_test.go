package httpin_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// R1.6.2 (FR-17a, US-507; Gateway): отзыв сертификата устройства
// организацией — право device.manage на устройстве (оператору — 403 без
// вызова модуля); запросивший и организация — из контекста запроса,
// причина — в перечне модуля выпуска; ответ — отозванные сертификаты и
// момент, с которого отзыв действует. Причина вне перечня — 422; запрос
// без тела — 400; устройство чужой организации — 404, как
// несуществующее.
func TestRevokeDeviceCertificateByReason(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgAdmin)
	tenant, user, device := uuid.New(), uuid.New(), uuid.New()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil)
	revokedAt := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	e.provisioning.EXPECT().RevokeCertificate(mock.Anything, provisioningport.RevokeCertificateRequest{
		DeviceID: device, Reason: "COMPROMISED", TenantID: tenant, RequestedByUserID: user,
	}).Return(provisioningport.RevokeCertificateResponse{RevokedSerialsHex: []string{"0a1b"}, RevokedAt: revokedAt,
		EffectiveAt: revokedAt, ActiveSessionTerminated: true, ClientIDBanned: true, FactoryCertDenylisted: true}, nil).Once()

	path := "/api/v1/organizations/" + tenant.String() + "/devices/" + device.String() + "/certificate/revoke"
	token := e.idp.Token(t, user, tenant)
	status, _, body := e.do(t, http.MethodPost, path, token, `{"reason":"compromised"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"deviceId":"`+device.String()+`","revokedSerials":["0a1b"],"revokedAt":"2026-10-11T09:00:00Z",
		"effectiveAt":"2026-10-11T09:00:00Z","activeSessionTerminated":true}`, string(body))

	e.provisioning.EXPECT().RevokeCertificate(mock.Anything, mock.Anything).
		Return(provisioningport.RevokeCertificateResponse{RevokedAt: revokedAt, EffectiveAt: revokedAt}, nil).Once()
	status, _, body = e.do(t, http.MethodPost, path, token, `{"reason":"lost"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"revokedSerials":[]`, "повтор — пустой перечень, а не null")

	status, _, body = e.do(t, http.MethodPost, path, token, `{"reason":"superseded"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, "ротация пользователю недоступна: %s", body)
	status, _, body = e.do(t, http.MethodPost, path, token, "")
	require.Equal(t, http.StatusBadRequest, status, string(body))

	operator := newEnv(t)
	operator.role(authz.OrgOperator)
	operator.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(device)).Return(authz.Placement{}, true, nil)
	status, _, body = operator.do(t, http.MethodPost, path, operator.idp.Token(t, user, tenant), `{"reason":"lost"}`)
	require.Equal(t, http.StatusForbidden, status, "оператор не отзывает: %s", body)

	foreign := uuid.New()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(foreign)).Return(authz.Placement{}, false, nil)
	fs, _, fbody := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/devices/"+foreign.String()+
		"/certificate/revoke", token, `{"reason":"lost"}`)
	require.Equal(t, http.StatusNotFound, fs, string(fbody))

	// Модуль выпуска сверяет организацию сам: устройство, перепривязанное
	// между проверкой права и отзывом, — тоже 404.
	e.provisioning.EXPECT().RevokeCertificate(mock.Anything, mock.Anything).Return(
		provisioningport.RevokeCertificateResponse{}, apperr.Wrap(apperr.NotFound, errors.New("не в организации"))).Once()
	ms, _, mbody := e.do(t, http.MethodPost, path, token, `{"reason":"decommissioned"}`)
	require.Equal(t, http.StatusNotFound, ms)
	assert.Equal(t, problemOf(t, fbody), problemOf(t, mbody))
}
