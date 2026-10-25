package sim_test

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

// fakeEndpoint — точка входа устройств с одним предложением: образ img,
// отчёты — в reports.
type fakeEndpoint struct {
	mu      sync.Mutex
	img     []byte
	offer   map[string]any
	reports []map[string]string
}

func newFakeEndpoint(t *testing.T, img []byte, version string, sv int) (*fakeEndpoint, sim.OTAConfig) {
	t.Helper()
	sum := sha256.Sum256(img)
	f := &fakeEndpoint{img: img, offer: map[string]any{
		"releaseId": "0199c0a0-7b1e-7c3a-9d6e-2f1a4b5c6d7e", "version": version, "secureVersion": sv,
		"sizeBytes": len(img), "sha256": hex.EncodeToString(sum[:]),
		"imagePath": "/api/v1/devices/firmware/0199c0a0-7b1e-7c3a-9d6e-2f1a4b5c6d7e/image",
	}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/devices/firmware/update":
			if r.URL.Query().Get("currentVersion") == version {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.NewEncoder(w).Encode(f.offer))
		case f.offer["imagePath"]:
			_, err := w.Write(f.img)
			assert.NoError(t, err)
		case "/api/v1/devices/firmware/report":
			raw, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			var rep map[string]string
			assert.NoError(t, json.Unmarshal(raw, &rep))
			f.reports = append(f.reports, rep)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return f, sim.OTAConfig{URL: srv.URL, ServerName: "example.com", Roots: roots, Certificate: tls.Certificate{}}
}

func digest(t *testing.T, i int) string {
	t.Helper()
	k := testkit.FirmwareSigningKey(t, i)
	d, err := domain.KeyDigest(&k.PublicKey)
	require.NoError(t, err)
	return d
}

// Эмуляция прошивки (R1.8.5): успешное обновление меняет версию и
// поднимает eFuse SECURE_VERSION; образ ключом, не выжженным в устройстве,
// не принимается (как esp_ota_end); неисправный образ откатывается без
// изменения eFuse; понижение secure_version и та же версия — отказ до
// загрузки. Отчёты — те же поля и причины, что у прошивки.
func TestUpdate(t *testing.T) {
	t.Parallel()
	burned := []string{digest(t, 0)}
	signed := func(v string, sv uint32, key int) []byte {
		return testkit.SignFirmware(t, testkit.FirmwareImage{Version: v, SecureVersion: sv}.Build(), testkit.FirmwareSigningKey(t, key))
	}
	for name, tc := range map[string]struct {
		img         []byte
		version     string
		sv          int
		dev         sim.Device
		outcome     domain.Outcome
		reason      string
		wantVersion string
		wantEfuse   int
	}{
		"успех с повышением secure_version": {signed("0.4.0", 2, 0), "0.4.0", 2,
			sim.Device{Version: "0.3.0", SecureVersion: 1, BurnedKeyDigests: burned},
			domain.OutcomeSucceeded, "", "0.4.0", 2},
		"ключ не выжжен в устройстве": {signed("0.4.0", 1, 1), "0.4.0", 1,
			sim.Device{Version: "0.3.0", SecureVersion: 1, BurnedKeyDigests: burned},
			domain.OutcomeFailed, sim.ReasonValidateFailed, "0.3.0", 1},
		"самопроверка не прошла — откат": {signed("0.4.0", 2, 0), "0.4.0", 2,
			sim.Device{Version: "0.3.0", SecureVersion: 1, BurnedKeyDigests: burned, Fault: sim.FaultSelfTest},
			domain.OutcomeRolledBack, sim.ReasonRolledBackAbort, "0.3.0", 1},
		"secure_version ниже eFuse": {signed("0.4.0", 1, 0), "0.4.0", 1,
			sim.Device{Version: "0.3.0", SecureVersion: 2, BurnedKeyDigests: burned},
			domain.OutcomeFailed, sim.ReasonSecureVersion, "0.3.0", 2},
		"предложение не новее": {signed("0.2.0", 1, 0), "0.2.0", 1,
			sim.Device{Version: "0.3.0", SecureVersion: 1, BurnedKeyDigests: burned},
			domain.OutcomeFailed, sim.ReasonNotNewer, "0.3.0", 1},
		"описание приложения не то": {signed("0.5.0", 1, 0), "0.4.0", 1,
			sim.Device{Version: "0.3.0", SecureVersion: 1, BurnedKeyDigests: burned},
			domain.OutcomeFailed, sim.ReasonMismatch, "0.3.0", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, cfg := newFakeEndpoint(t, tc.img, tc.version, tc.sv)
			dev := tc.dev
			res, err := sim.Update(t.Context(), cfg, &dev)
			require.NoError(t, err)
			assert.True(t, res.Offered)
			assert.Equal(t, tc.outcome, res.Outcome)
			assert.Equal(t, tc.reason, res.Reason)
			assert.Equal(t, tc.wantVersion, dev.Version)
			assert.Equal(t, tc.wantEfuse, dev.SecureVersion)
			require.Len(t, f.reports, 1)
			assert.Equal(t, map[string]string{"releaseId": "0199c0a0-7b1e-7c3a-9d6e-2f1a4b5c6d7e",
				"outcome": sim.WireOutcome[tc.outcome], "reason": tc.reason}, f.reports[0])
		})
	}
}

// Устройство на версии выпуска: предложения нет, отчёта нет.
func TestUpdate_NoOffer(t *testing.T) {
	t.Parallel()
	f, cfg := newFakeEndpoint(t, nil, "0.4.0", 1)
	dev := sim.Device{Version: "0.4.0", SecureVersion: 1}
	res, err := sim.Update(t.Context(), cfg, &dev)
	require.NoError(t, err)
	assert.False(t, res.Offered)
	assert.Empty(t, f.reports)
}
