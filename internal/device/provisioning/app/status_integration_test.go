//go:build integration

package app_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
)

// Состояние сертификата для консоли поддержки (FR-34a, US-704; R1.4.4):
// последний выпущенный сертификат устройства с состоянием и сроками;
// после отзыва — REVOKED с причиной; по серийному номеру — именно он;
// устройство без сертификатов — NotFound; без устройства — Invalid.
func TestGetCertificateStatus(t *testing.T) {
	e := newEnv(t)
	id, serial := e.device(t, "PROVISIONED")
	_, err := e.svc.GetCertificateStatus(t.Context(), port.GetCertificateStatusRequest{DeviceID: id})
	assert.True(t, apperr.Is(err, apperr.NotFound), "не выпускался")

	issued, err := e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), factoryFP())
	require.NoError(t, err)
	st, err := e.svc.GetCertificateStatus(t.Context(), port.GetCertificateStatusRequest{DeviceID: id})
	require.NoError(t, err)
	assert.Equal(t, issued.CertificateSerialHex, st.CertificateSerialHex)
	assert.Equal(t, "ISSUED", st.State)
	assert.Equal(t, id, st.DeviceID)
	assert.Equal(t, issued.ExpiresAt.UTC(), st.ExpiresAt.UTC())
	assert.Empty(t, st.RevocationReason)

	_, err = e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "UNBOUND"})
	require.NoError(t, err)
	st, err = e.svc.GetCertificateStatus(t.Context(), port.GetCertificateStatusRequest{DeviceID: id,
		CertificateSerialHex: issued.CertificateSerialHex})
	require.NoError(t, err)
	assert.Equal(t, "REVOKED", st.State)
	assert.Equal(t, "UNBOUND", st.RevocationReason)
	assert.False(t, st.RevokedAt.IsZero())

	_, err = e.svc.GetCertificateStatus(t.Context(), port.GetCertificateStatusRequest{DeviceID: id, CertificateSerialHex: "ff"})
	assert.True(t, apperr.Is(err, apperr.NotFound))
	_, err = e.svc.GetCertificateStatus(t.Context(), port.GetCertificateStatusRequest{DeviceID: uuid.Nil})
	assert.True(t, apperr.Is(err, apperr.Invalid))
}
