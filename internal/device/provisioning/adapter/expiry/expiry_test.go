package expiry_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"alveola/internal/device/provisioning/adapter/expiry"
)

// cert — сертификат PEM: CA либо конечный, подписанный parent (nil —
// самоподписанный).
func cert(t *testing.T, name string, isCA bool, notAfter time.Time, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter,
		IsCA: isCA, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	if parent == nil {
		parent, parentKey = tpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, parent, &key.PublicKey, parentKey)
	require.NoError(t, err)
	c, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return c, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// Набор доверия: корень и промежуточный центр — оба центры; конечный
// сертификат в наборе (бывает при ручной сборке) центром не считается.
func TestParseCAs(t *testing.T) {
	t.Parallel()
	rootAfter := time.Now().Add(10 * 365 * 24 * time.Hour).Truncate(time.Second)
	issuingAfter := time.Now().Add(20 * 24 * time.Hour).Truncate(time.Second)
	root, rootKey, rootPEM := cert(t, "Alveola Device Root", true, rootAfter, nil, nil)
	_, _, issuingPEM := cert(t, "Alveola Device Issuing", true, issuingAfter, root, rootKey)
	_, _, leafPEM := cert(t, "device", false, issuingAfter, root, rootKey)

	cas, err := expiry.ParseCAs(append(append(rootPEM, issuingPEM...), leafPEM...))
	require.NoError(t, err)
	assert.Equal(t, []expiry.CA{
		{Name: "Alveola Device Root", NotAfter: rootAfter.UTC()},
		{Name: "Alveola Device Issuing", NotAfter: issuingAfter.UTC()},
	}, cas)

	_, err = expiry.ParseCAs(leafPEM)
	require.Error(t, err, "набор без центров")
}

func collect(t *testing.T, reader *sdkmetric.ManualReader) map[string][]metricdata.DataPoint[float64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	out := map[string][]metricdata.DataPoint[float64]{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch d := m.Data.(type) {
			case metricdata.Gauge[float64]:
				out[m.Name] = d.DataPoints
			case metricdata.Gauge[int64]:
				for _, p := range d.DataPoints {
					out[m.Name] = append(out[m.Name], metricdata.DataPoint[float64]{Attributes: p.Attributes, Value: float64(p.Value)})
				}
			}
		}
	}
	return out
}

// Показатели: срок каждого центра с меткой ca, счёт сертификатов; отказ
// счёта — без рядов сертификатов, но со сроками центров.
func TestRegister(t *testing.T) {
	t.Parallel()
	notAfter := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	fail := false
	count := func(context.Context) (int64, int64, error) {
		if fail {
			return 0, 0, errors.New("база недоступна")
		}
		return 200, 3, nil
	}
	require.NoError(t, expiry.Register(mp, []expiry.CA{{Name: "Alveola Device Issuing", NotAfter: notAfter}}, count,
		slog.New(slog.DiscardHandler)))

	got := collect(t, reader)
	require.Len(t, got[expiry.CAExpiryMetric], 1)
	ca, _ := got[expiry.CAExpiryMetric][0].Attributes.Value("ca")
	assert.Equal(t, "Alveola Device Issuing", ca.AsString())
	assert.InDelta(t, float64(notAfter.Unix()), got[expiry.CAExpiryMetric][0].Value, 0)
	assert.InDelta(t, 200, got[expiry.ActiveMetric][0].Value, 0)
	assert.InDelta(t, 3, got[expiry.ExpiringMetric][0].Value, 0)

	fail = true
	got = collect(t, reader)
	assert.Len(t, got[expiry.CAExpiryMetric], 1)
	assert.Empty(t, got[expiry.ActiveMetric])
	assert.Empty(t, got[expiry.ExpiringMetric])
}
