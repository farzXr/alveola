//go:build integration

package crl_test

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/adapter/crl"
	"alveola/internal/device/provisioning/adapter/repo"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// fakeCA — центр, выпускающий список с заданным номером; down — недоступен.
type fakeCA struct {
	mu     sync.Mutex
	pki    *testkit.TestPKI
	number int64
	down   bool
}

func (f *fakeCA) CRL(context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errors.New("центр недоступен")
	}
	now := time.Now()
	return x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
		Number: big.NewInt(f.number), ThisUpdate: now.Add(-time.Minute), NextUpdate: now.Add(24 * time.Hour),
	}, f.pki.DeviceIssuing.Cert, f.pki.DeviceIssuing.Key)
}

func (f *fakeCA) set(number int64, down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.number, f.down = number, down
}

func newPublisher(t *testing.T, pool *pg.Pool, ca *fakeCA) *crl.Publisher {
	t.Helper()
	p, err := crl.NewPublisher(pool, ca, repo.CRLs{}, clock.System{}, 50*time.Millisecond, nil, nil)
	require.NoError(t, err)
	return p
}

func get(t *testing.T, h http.Handler) (int, []byte) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, crl.Path, nil))
	b, err := io.ReadAll(rec.Result().Body)
	require.NoError(t, err)
	return rec.Code, b
}

// Точка публикации (10f/05): до первого получения — 503; после — DER
// списка; вторая реплика берёт список из базы, когда центр недоступен;
// устаревший ответ центра не откатывает список назад.
func TestPublisher_RefreshReloadAndServe(t *testing.T) {
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	ca := &fakeCA{pki: testkit.PKI(t), number: 7}

	first := newPublisher(t, pool, ca)
	status, _ := get(t, first)
	assert.Equal(t, http.StatusServiceUnavailable, status, "списка нет ни в памяти, ни в базе")

	require.NoError(t, first.Refresh(t.Context()))
	status, der := get(t, first)
	require.Equal(t, http.StatusOK, status)
	l, err := x509.ParseRevocationList(der)
	require.NoError(t, err)
	assert.Equal(t, int64(7), l.Number.Int64())

	// Вторая реплика перезапущена при недоступном центре: отдаёт список,
	// полученный первой.
	ca.set(8, true)
	second := newPublisher(t, pool, ca)
	status, der = get(t, second)
	require.Equal(t, http.StatusOK, status)
	l, err = x509.ParseRevocationList(der)
	require.NoError(t, err)
	assert.Equal(t, int64(7), l.Number.Int64())

	// Центр вернулся с номером 8; затем устаревший ответ (номер 6) не
	// заменяет ни память, ни базу.
	ca.set(8, false)
	require.NoError(t, second.Refresh(t.Context()))
	ca.set(6, false)
	require.NoError(t, first.Refresh(t.Context()))
	assert.Equal(t, int64(8), second.Current().Number.Int64())
	require.NoError(t, first.Reload(t.Context()))
	assert.Equal(t, int64(8), first.Current().Number.Int64(), "в базе — номер 8, а не 6")
}

// Run: при недоступном центре цикл не останавливается и отдаёт список из
// базы; центр вернулся — новый список не позже чем через интервал.
func TestPublisher_RunFallsBackToStored(t *testing.T) {
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	ca := &fakeCA{pki: testkit.PKI(t), number: 3}
	require.NoError(t, newPublisher(t, pool, ca).Refresh(t.Context()))

	ca.set(4, true)
	p := newPublisher(t, pool, ca)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	require.Eventually(t, func() bool { c := p.Current(); return c != nil && c.Number.Int64() == 3 },
		5*time.Second, 20*time.Millisecond, "сохранённый список при недоступном центре")
	ca.set(4, false)
	require.Eventually(t, func() bool { return p.Current().Number.Int64() == 4 }, 5*time.Second, 20*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
}
