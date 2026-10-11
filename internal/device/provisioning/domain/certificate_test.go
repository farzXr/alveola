package domain_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"alveola/internal/device/provisioning/domain"
)

// Правила выпуска (10f/01, rebootstrapRule) — таблица решений.
func TestDecide(t *testing.T) {
	now := time.Now()
	valid := domain.Certificate{ID: uuid.New(), PublicKeyHash: "k1", State: domain.StateIssued, ExpiresAt: now.Add(time.Hour)}
	expired := domain.Certificate{ID: uuid.New(), PublicKeyHash: "k1", State: domain.StateIssued, ExpiresAt: now.Add(-time.Minute)}
	revoked := domain.Certificate{ID: uuid.New(), PublicKeyHash: "k1", State: domain.StateRevoked, ExpiresAt: now.Add(time.Hour)}
	rebound := domain.Certificate{ID: uuid.New(), PublicKeyHash: "k0", State: domain.StateRevoked,
		RevocationReason: domain.ReasonRebound, ExpiresAt: now.Add(time.Hour)}
	unbound := domain.DeviceRecord{Status: "PROVISIONED"}
	bound := domain.DeviceRecord{Status: "BOUND", Bound: true}

	cases := []struct {
		name     string
		device   domain.DeviceRecord
		denied   bool
		previous []domain.Certificate
		key      string
		want     domain.Decision
		err      error
	}{
		{"первый выпуск непривязанного", unbound, false, nil, "k1", domain.DecisionIssue, nil},
		{"первый выпуск привязанного", bound, false, nil, "k1", domain.DecisionIssue, nil},
		{"повтор с тем же ключом", bound, false, []domain.Certificate{valid}, "k1", domain.DecisionReturnExisting, nil},
		{"привязанное, новый ключ", bound, false, []domain.Certificate{valid}, "k2", 0, domain.ErrRebootstrapBound},
		{"привязанное, прежний истёк", bound, false, []domain.Certificate{expired}, "k1", 0, domain.ErrRebootstrapBound},
		{"привязанное, прежний отозван", bound, false, []domain.Certificate{revoked}, "k1", 0, domain.ErrRebootstrapBound},
		{"непривязанное, новый ключ", unbound, false, []domain.Certificate{valid}, "k2", domain.DecisionIssue, nil},
		{"непривязанное, тот же ключ истёк", unbound, false, []domain.Certificate{expired}, "k1", domain.DecisionIssue, nil},
		{"заблокированное", domain.DeviceRecord{Status: domain.DeviceStatusBlocked}, false, nil, "k1", 0, domain.ErrDeviceBlocked},
		{"запрещённый заводской", unbound, true, nil, "k1", 0, domain.ErrFactoryDenied},
		{"запрещённый, даже с прежним ключом", bound, true, []domain.Certificate{valid}, "k1", 0, domain.ErrFactoryDenied},
		// R1.4.5: после принудительной перепривязки — однократный выпуск.
		{"привязанное, последний отозван перепривязкой", bound, false, []domain.Certificate{rebound, valid}, "k2",
			domain.DecisionIssue, nil},
		{"привязанное, после перепривязки уже выпущен новый", bound, false, []domain.Certificate{valid, rebound}, "k2", 0,
			domain.ErrRebootstrapBound},
		{"привязанное, последний отозван не перепривязкой", bound, false, []domain.Certificate{revoked, rebound}, "k2", 0,
			domain.ErrRebootstrapBound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, existing, err := domain.Decide(c.device, c.denied, c.previous, c.key, now)
			assert.ErrorIs(t, err, c.err)
			assert.Equal(t, c.want, got)
			if got == domain.DecisionReturnExisting {
				assert.Equal(t, valid.ID, existing.ID)
			}
		})
	}
}

// Коды причин списка отзыва (RFC 5280, раздел 5.3.1).
func TestCRLReasonCode(t *testing.T) {
	assert.Equal(t, 1, domain.ReasonCompromised.CRLReasonCode())
	assert.Equal(t, 3, domain.ReasonUnbound.CRLReasonCode())
	assert.Equal(t, 4, domain.ReasonSuperseded.CRLReasonCode())
	assert.Equal(t, 5, domain.ReasonDecommissioned.CRLReasonCode())
}
