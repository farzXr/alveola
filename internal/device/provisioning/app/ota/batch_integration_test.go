//go:build integration

package ota_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/app/ota"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/testkit"
)

// serialOf — серийный номер устройства фикстуры (env.device).
func serialOf(id uuid.UUID) string { return "ALV-" + id.String()[:8] }

// R1.8.5: выкат на партию — группа серийными номерами файла партии
// (номер не из реестра — 404 со всеми такими номерами, выката нет);
// ключ подписи выпуска обязан быть среди выжженных в партии (иначе 409 —
// образ не запустит ни одно устройство); пополнение группы следующей
// частью партии.
func TestRollout_Batch(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 3)
	r := e.publish(t, "0.3.0", 1)
	sample, a, b := e.device(t), e.device(t), e.device(t)
	own, err := domain.KeyDigest(&e.key.PublicKey)
	require.NoError(t, err)
	other, err := domain.KeyDigest(&testkit.FirmwareSigningKey(t, 1).PublicKey)
	require.NoError(t, err)
	assert.Equal(t, own, r.SignerKeyDigest, "дайджест ключа подписи — как у espsecure и eFuse")

	_, err = e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.3.0", Serials: []string{serialOf(sample), "ALV-missing"}})
	require.Equal(t, apperr.NotFound, apperr.KindOf(err), "%v", err)
	assert.Contains(t, err.Error(), "ALV-missing")
	_, err = e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.3.0", Serials: []string{serialOf(sample)},
		KeyDigests: []string{other}})
	require.Equal(t, apperr.Conflict, apperr.KindOf(err), "%v", err)
	require.ErrorIs(t, err, domain.ErrSignerNotBurned)
	_, err = e.svc.RolloutStatus(t.Context())
	require.Equal(t, apperr.NotFound, apperr.KindOf(err), "отказ — без выката")

	_, err = e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.3.0", Serials: []string{serialOf(sample)},
		KeyDigests: []string{other, own}})
	require.NoError(t, err)
	_, ok := e.check(t, sample, "0.2.0")
	assert.True(t, ok, "устройство-образец")
	_, ok = e.check(t, a, "0.2.0")
	assert.False(t, ok, "остальная партия — после образца")

	_, err = e.svc.ChangeRollout(t.Context(), ota.Change{AddSerials: []string{serialOf(a), serialOf(b)}})
	require.NoError(t, err)
	_, ok = e.check(t, a, "0.2.0")
	assert.True(t, ok, "группа OTA партии")
	st, err := e.svc.RolloutStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 3, st.GroupSize)
}

// R1.8.5: остановка по доле отказов среди завершивших обновление —
// абсолютного порога нет; 1 отказ при 3 успехах (25 %) при пороге 25 % не
// останавливает, второй отказ (2 из 5 — 40 %) останавливает.
func TestRollout_FailureShare(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	r := e.publish(t, "0.3.0", 1)
	devs := []uuid.UUID{e.device(t), e.device(t), e.device(t), e.device(t), e.device(t)}
	got, err := e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.3.0", Devices: devs, MaxFailurePercent: 25})
	require.NoError(t, err)
	assert.Equal(t, domain.NoFailureLimit, got.MaxFailures, "с порогом доли абсолютного порога нет")
	assert.Equal(t, 25, got.MaxFailurePercent)
	for _, d := range devs {
		_, ok := e.check(t, d, "0.2.0")
		require.True(t, ok)
	}
	for _, d := range devs[:3] {
		require.NoError(t, e.svc.Report(t.Context(), d, r.ID, domain.OutcomeSucceeded, ""))
	}
	require.NoError(t, e.svc.Report(t.Context(), devs[3], r.ID, domain.OutcomeRolledBack, "ESP_OTA_IMG_ABORTED"))
	st, err := e.svc.RolloutStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, domain.RolloutRunning, st.Rollout.State, "25 % — не выше порога")
	require.NoError(t, e.svc.Report(t.Context(), devs[4], r.ID, domain.OutcomeFailed, "ESP_ERR_OTA_VALIDATE_FAILED"))
	st, err = e.svc.RolloutStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, domain.RolloutPaused, st.Rollout.State)
	assert.Equal(t, domain.PauseFailureThreshold, st.Rollout.PauseReason)
	assert.Equal(t, 2, st.Failures)

	// Порогов не может не быть совсем.
	zero := 0
	_, err = e.svc.ChangeRollout(t.Context(), ota.Change{MaxFailurePercent: &zero})
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err))
}

// R1.8.5, R1.0.3 4.6.1: повышение secure_version — только с
// подтверждением числом (409 без него, предложения нет); после выката
// выпуск с меньшим secure_version не выкатывается (409); статус показывает
// выкаченный secure_version.
func TestRollout_SecureVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 3)
	e.publish(t, "0.3.0", 1)
	e.publish(t, "0.4.0", 2)
	d := e.device(t)

	_, err := e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.4.0", Devices: []uuid.UUID{d}})
	require.ErrorIs(t, err, domain.ErrSecureVersionUnconfirmed)
	assert.Equal(t, apperr.Conflict, apperr.KindOf(err))
	_, err = e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.4.0", Devices: []uuid.UUID{d}, ConfirmSecureVersion: 3})
	require.ErrorIs(t, err, domain.ErrSecureVersionUnconfirmed, "подтверждено не то число")

	_, err = e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.4.0", Devices: []uuid.UUID{d}, ConfirmSecureVersion: 2})
	require.NoError(t, err)
	st, err := e.svc.RolloutStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, st.BaselineSecureVersion, "выкаченным считается и начатый выкат")
	_, err = e.svc.ChangeRollout(t.Context(), ota.Change{State: domain.RolloutCancelled})
	require.NoError(t, err)

	_, err = e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.3.0", Devices: []uuid.UUID{d}})
	require.ErrorIs(t, err, domain.ErrSecureVersionBelow, "отменённый выкат мог поднять eFuse части устройств")
	assert.Equal(t, apperr.Conflict, apperr.KindOf(err))
}
