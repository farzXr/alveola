package domain_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
)

// Правила ротации (10f/03): окно 14 суток, новый ключ, идемпотентность по
// ключу при повторе, отзыв прежней замены на другой ключ, статус отзыва.
func TestDecideRotation(t *testing.T) {
	now := time.Now()
	dev := domain.DeviceRecord{Status: "BOUND", Bound: true}
	inWindow := domain.Certificate{ID: uuid.New(), SerialHex: "a1", PublicKeyHash: "k1", State: domain.StateActive,
		ExpiresAt: now.Add(10 * 24 * time.Hour)}
	early := inWindow
	early.ExpiresAt = now.Add(30 * 24 * time.Hour)
	successor := domain.Certificate{ID: uuid.New(), SerialHex: "b2", PublicKeyHash: "k2", State: domain.StateIssued,
		ExpiresAt: now.Add(90 * 24 * time.Hour)}
	pending := inWindow
	pending.State, pending.SupersededBy = domain.StatePendingSupersede, successor.ID
	revoked := inWindow
	revoked.State = domain.StateRevoked
	expired := inWindow
	expired.ExpiresAt = now.Add(-time.Minute)

	plan, err := domain.DecideRotation(dev, []domain.Certificate{inWindow}, "a1", "k2", now)
	require.NoError(t, err)
	assert.Nil(t, plan.Existing)
	assert.Empty(t, plan.Revoke)
	assert.Equal(t, inWindow, plan.Current)

	_, err = domain.DecideRotation(dev, []domain.Certificate{early}, "a1", "k2", now)
	require.ErrorIs(t, err, domain.ErrRotationTooEarly)

	_, err = domain.DecideRotation(dev, []domain.Certificate{inWindow}, "a1", "k1", now)
	e, ok := domain.IsCSRError(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, domain.CSRKeyReused, e.Code, "ротация на тот же ключ — отказ")

	plan, err = domain.DecideRotation(dev, []domain.Certificate{successor, pending}, "a1", "k2", now)
	require.NoError(t, err)
	require.NotNil(t, plan.Existing, "повтор с тем же ключом — та же замена (TC-FR17c-01)")
	assert.Equal(t, successor.ID, plan.Existing.ID)

	plan, err = domain.DecideRotation(dev, []domain.Certificate{successor, pending}, "a1", "k3", now)
	require.NoError(t, err)
	assert.Nil(t, plan.Existing)
	assert.Equal(t, []domain.Certificate{successor}, plan.Revoke, "замена на другой ключ отзывается сразу")

	pendingEarly := pending
	pendingEarly.ExpiresAt = now.Add(30 * 24 * time.Hour)
	_, err = domain.DecideRotation(dev, []domain.Certificate{successor, pendingEarly}, "a1", "k3", now)
	require.NoError(t, err, "ожидающий замещения — ротация уже начата, окно не проверяется")

	for name, certs := range map[string][]domain.Certificate{
		"отозван": {revoked}, "истёк": {expired}, "чужой номер": {inWindow},
	} {
		serial := "a1"
		if name == "чужой номер" {
			serial = "ff"
		}
		_, err = domain.DecideRotation(dev, certs, serial, "k9", now)
		require.ErrorIs(t, err, domain.ErrCurrentInvalid, name)
	}
	_, err = domain.DecideRotation(domain.DeviceRecord{Status: domain.DeviceStatusBlocked}, []domain.Certificate{inWindow}, "a1", "k2", now)
	require.ErrorIs(t, err, domain.ErrDeviceBlocked)
}

// Подтверждение переводит в ACTIVE только выпущенный и действующий.
func TestCertificate_Activates(t *testing.T) {
	now := time.Now()
	c := domain.Certificate{State: domain.StateIssued, ExpiresAt: now.Add(time.Hour)}
	assert.True(t, c.Activates(now))
	c.State = domain.StateActive
	assert.False(t, c.Activates(now))
	c.State = domain.StateIssued
	c.ExpiresAt = now.Add(-time.Second)
	assert.False(t, c.Activates(now))
}
