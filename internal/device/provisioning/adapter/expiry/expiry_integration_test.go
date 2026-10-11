//go:build integration

package expiry_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/adapter/expiry"
	"alveola/internal/device/provisioning/adapter/repo"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// Счёт по реестру под ролью выпуска (И-10): действующие — только ACTIVE;
// истекающие — раньше чем через 14 суток.
func TestCounting(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	now := time.Now().UTC().Truncate(time.Second)
	for i, c := range []struct {
		status string
		left   time.Duration
	}{
		{"ACTIVE", 60 * 24 * time.Hour},
		{"ACTIVE", 10 * 24 * time.Hour},
		{"ACTIVE", 13*24*time.Hour + 23*time.Hour},
		{"PENDING_SUPERSEDE", 2 * 24 * time.Hour},
		{"ISSUED", 80 * 24 * time.Hour},
	} {
		device := uuid.New()
		_, err := admin.Exec(t.Context(), `INSERT INTO devices.devices (device_id, serial_number, status) VALUES ($1, $2, 'PROVISIONED')`,
			device, "SN-EXP-"+device.String()[:8])
		require.NoError(t, err)
		_, err = admin.Exec(t.Context(), `
			INSERT INTO devices.device_certificates (certificate_id, device_id, serial_hex, fingerprint_sha256,
			    public_key_sha256, certificate_pem, status, issued_at, expires_at)
			VALUES ($1, $2, $3, repeat('a', 64), repeat('b', 64), 'PEM', $4, $5, $6)`,
			uuid.New(), device, "ab"+string(rune('0'+i)), c.status, now.Add(c.left-90*24*time.Hour+time.Minute), now.Add(c.left))
		require.NoError(t, err)
	}
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 2})
	require.NoError(t, err)
	t.Cleanup(closePool)

	active, expiring, err := expiry.Counting(pool, repo.Expiry{}, clock.NewFake(now))(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(3), active)
	assert.Equal(t, int64(2), expiring)
}
