package token

import (
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/clock"
)

const secret = "unit-test-device-token-secret-0001" // gitleaks:allow

// Токен подписан HS256 секретом брокера, subject — идентификатор
// устройства, срок — ttl от текущего момента часов.
func TestIssue_Claims(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	s, err := New([]byte(secret), 90*24*time.Hour, clock.NewFake(now))
	require.NoError(t, err)
	id := uuid.New()

	tok, err := s.Issue(id)
	require.NoError(t, err)
	assert.Equal(t, now.Add(90*24*time.Hour), tok.ExpiresAt)

	parsed, err := jwt.ParseSigned(tok.Value, []jose.SignatureAlgorithm{jose.HS256})
	require.NoError(t, err)
	var claims jwt.Claims
	require.NoError(t, parsed.Claims([]byte(secret), &claims))
	assert.Equal(t, id.String(), claims.Subject)
	assert.Equal(t, IssuerName, claims.Issuer)
	assert.Equal(t, now, claims.IssuedAt.Time().UTC())
	assert.Equal(t, tok.ExpiresAt, claims.Expiry.Time().UTC())

	// Другим секретом подпись не проверяется.
	var other jwt.Claims
	require.Error(t, parsed.Claims([]byte("another-secret-of-sufficient-length-01"), &other))
}

func TestNew_Rejects(t *testing.T) {
	t.Parallel()
	_, err := New([]byte("short"), time.Hour, clock.System{})
	require.ErrorIs(t, err, ErrWeakSecret)
	_, err = New([]byte(secret), 0, clock.System{})
	require.Error(t, err)

	s, err := New([]byte(secret), time.Hour, clock.System{})
	require.NoError(t, err)
	_, err = s.Issue(uuid.Nil)
	require.Error(t, err)
}
