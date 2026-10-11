package domain_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
)

// Цели отзыва: «все действующие» либо один по серийному номеру; уже
// отозванный и истёкший не отзываются повторно, чужой номер — ошибка.
func TestRevocationTargets(t *testing.T) {
	now := time.Now()
	active := domain.Certificate{SerialHex: "a1", State: domain.StateActive, ExpiresAt: now.Add(time.Hour)}
	issued := domain.Certificate{SerialHex: "b2", State: domain.StateIssued, ExpiresAt: now.Add(time.Hour)}
	pending := domain.Certificate{SerialHex: "c3", State: domain.StatePendingSupersede, ExpiresAt: now.Add(time.Hour)}
	revoked := domain.Certificate{SerialHex: "d4", State: domain.StateRevoked, ExpiresAt: now.Add(time.Hour)}
	expired := domain.Certificate{SerialHex: "e5", State: domain.StateIssued, ExpiresAt: now.Add(-time.Minute)}
	all := []domain.Certificate{active, issued, pending, revoked, expired}

	got, err := domain.RevocationTargets(all, "", now)
	require.NoError(t, err)
	assert.Equal(t, []domain.Certificate{active, issued, pending}, got)

	got, err = domain.RevocationTargets(all, "b2", now)
	require.NoError(t, err)
	assert.Equal(t, []domain.Certificate{issued}, got)

	got, err = domain.RevocationTargets(all, "d4", now)
	require.NoError(t, err, "повторный отзыв — пустой набор, а не ошибка")
	assert.Empty(t, got)

	_, err = domain.RevocationTargets(all, "ff", now)
	require.ErrorIs(t, err, domain.ErrUnknownCertificate)

	got, err = domain.RevocationTargets(nil, "", now)
	require.NoError(t, err, "устройство без сертификатов (R0) — нечего отзывать")
	assert.Empty(t, got)
}

// Разрыв сессии и запрет — у всех причин, кроме SUPERSEDED (10f/04).
func TestRevocationReason_TerminatesSession(t *testing.T) {
	for _, r := range []domain.RevocationReason{domain.ReasonUnbound, domain.ReasonRebound, domain.ReasonCompromised,
		domain.ReasonTenantDeleted, domain.ReasonLost, domain.ReasonDecommissioned} {
		assert.True(t, r.Valid(), r)
		assert.True(t, r.TerminatesSession(), r)
	}
	assert.True(t, domain.ReasonSuperseded.Valid())
	assert.False(t, domain.ReasonSuperseded.TerminatesSession())
	assert.False(t, domain.RevocationReason("STOLEN").Valid())
	assert.False(t, domain.RevocationReason("").Valid())
}

func signCRL(t *testing.T, number int64, revoked ...*big.Int) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCRLSign | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, key.Public(), key)
	require.NoError(t, err)
	ca, err = x509.ParseCertificate(der)
	require.NoError(t, err)
	var entries []x509.RevocationListEntry
	for _, s := range revoked {
		entries = append(entries, x509.RevocationListEntry{SerialNumber: s, RevocationTime: now})
	}
	crl, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
		Number: big.NewInt(number), ThisUpdate: now.Add(-time.Minute), NextUpdate: now.Add(24 * time.Hour),
		RevokedCertificateEntries: entries,
	}, ca, key)
	require.NoError(t, err)
	return crl
}

// Разбор списка: номер, сроки, отозванные; «новее» — только по номеру.
func TestParseCRL(t *testing.T) {
	fetched := time.Now()
	c5, err := domain.ParseCRL(signCRL(t, 5, big.NewInt(42)), fetched)
	require.NoError(t, err)
	assert.Equal(t, int64(5), c5.Number.Int64())
	assert.Equal(t, 1, c5.Revoked)
	assert.True(t, c5.Contains(big.NewInt(42)))
	assert.False(t, c5.Contains(big.NewInt(43)))
	assert.True(t, c5.NextUpdate.After(c5.ThisUpdate))
	assert.Equal(t, fetched.UTC(), c5.FetchedAt)

	c6, err := domain.ParseCRL(signCRL(t, 6), fetched)
	require.NoError(t, err)
	assert.True(t, c6.NewerThan(c5))
	assert.False(t, c5.NewerThan(c6))
	assert.False(t, c5.NewerThan(c5), "тот же номер — не новее")
	assert.True(t, c5.NewerThan(domain.CRL{}), "любой список новее отсутствующего")

	_, err = domain.ParseCRL([]byte("не список"), fetched)
	require.ErrorIs(t, err, domain.ErrCRLInvalid)
}
