//go:build integration

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

// pilotDevice — устройство партии в эмуляции: идентичность и состояние
// прошивки (версия, eFuse SECURE_VERSION, выжженные дайджесты ключей).
type pilotDevice struct {
	serial string
	cfg    sim.OTAConfig
	state  sim.Device
}

// writeBatch — файл партии (CSV, колонка serial_number) из устройств.
func writeBatch(t *testing.T, dir, name string, devs []*pilotDevice) string {
	t.Helper()
	lines := []string{"serial_number"}
	for _, d := range devs {
		lines = append(lines, d.serial)
	}
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600))
	return path
}

// writeSigned — образ версии v, подписанный ключом теста key.
func writeSigned(t *testing.T, dir, v string, sv uint32, key int) string {
	t.Helper()
	img := testkit.SignFirmware(t, testkit.FirmwareImage{Version: v, SecureVersion: sv}.Build(), testkit.FirmwareSigningKey(t, key))
	path := filepath.Join(dir, v+".bin")
	require.NoError(t, os.WriteFile(path, img, 0o600))
	return path
}

// update — цикл проверки обновления каждым устройством; исходы по
// устройствам.
func update(t *testing.T, devs []*pilotDevice) []sim.OTAResult {
	t.Helper()
	out := make([]sim.OTAResult, 0, len(devs))
	for _, d := range devs {
		res, err := sim.Update(t.Context(), d.cfg, &d.state)
		require.NoError(t, err, d.serial)
		out = append(out, res)
	}
	return out
}

func outcomes(rs []sim.OTAResult) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		if !r.Offered {
			out = append(out, "-")
			continue
		}
		out = append(out, sim.WireOutcome[r.Outcome])
	}
	return out
}

// R1.8.5: процедура выпуска OTA на партии пилота сквозь serve, точку входа
// устройств и подкоманды выпуска — на эмуляции устройств партии
// (test/devicesim/sim: та же логика, что у прошивки, вместо плат):
//
//  1. ключи подписи сервера совпадают с выжженными в партии (firmware keys);
//  2. обычный выпуск — устройство-образец, затем группа OTA, затем остальные
//     (R1.0.3, раздел 4.8); выкат завершается;
//  3. выпуск, повышающий secure_version, без подтверждения не начинается, с
//     подтверждением — eFuse устройств поднимается, понижение после этого
//     не выкатывается;
//  4. выпуск, ключа которого нет в устройствах партии, не начинается;
//  5. неисправный выпуск останавливается сам по доле отказов — оставшиеся
//     устройства его не получают;
//  6. этап rest: порог отказов 1 сменяется порогом доли, и единичный отказ
//     выкат не останавливает.
func TestServe_R185_PilotRollout(t *testing.T) {
	dir := setFirmwareEnv(t)
	_, deviceAddr := startAppWithDevices(t)
	p := testkit.PKI(t)

	prefix := "R185-" + uuid.NewString()[:6]
	serials := make([]string, 8)
	for i := range serials {
		serials[i] = prefix + "-" + string(rune('a'+i))
	}
	k0, err := domain.KeyDigest(&testkit.FirmwareSigningKey(t, 0).PublicKey)
	require.NoError(t, err)
	k1, err := domain.KeyDigest(&testkit.FirmwareSigningKey(t, 1).PublicKey)
	require.NoError(t, err)
	burned := []string{k0, k1}
	var devs []*pilotDevice
	for _, row := range importBatch(t, serials...) {
		id := uuid.MustParse(row[1])
		op, err := sim.Bootstrap(t.Context(), sim.BootstrapConfig{URL: "https://" + deviceAddr, ServerName: "localhost",
			Roots: p.ServerPool(), Factory: factoryTLS(t, id, row[0]), BrokerServerName: "localhost"})
		require.NoError(t, err)
		devs = append(devs, &pilotDevice{serial: row[0],
			cfg:   sim.OTAConfig{URL: "https://" + deviceAddr, ServerName: "localhost", Roots: p.ServerPool(), Certificate: op.Certificate},
			state: sim.Device{Version: "0.3.0", SecureVersion: domain.FactorySecureVersion, BurnedKeyDigests: burned}})
	}
	sample, group, rest := devs[:1], devs[1:5], devs[5:]
	digests := filepath.Join(dir, "digests.txt")
	require.NoError(t, os.WriteFile(digests, []byte(k0+"\n"+k1+"\n"), 0o600))

	// 1. Ключи сервера — выжженные в партии.
	out, err := cli(t, "firmware", "keys", "--digests", digests)
	require.NoError(t, err)
	assert.Contains(t, out, "key 0: "+k0)
	assert.Contains(t, out, "совпадают с выжженными")

	// 2. Обычный выпуск по группам.
	_, err = cli(t, "firmware", "publish", "--file", writeSigned(t, dir, "0.4.0", 1, 0))
	require.NoError(t, err)
	out, err = cli(t, "firmware", "rollout", "start", "--version", "0.4.0", "--batch", writeBatch(t, dir, "sample.csv", sample),
		"--key-digests", digests)
	require.NoError(t, err)
	assert.Contains(t, out, "max_failures: 1")
	assert.Equal(t, []string{"succeeded"}, outcomes(update(t, sample)), "устройство-образец")
	assert.Equal(t, []string{"-", "-", "-", "-"}, outcomes(update(t, group)), "остальным — после образца")
	_, err = cli(t, "firmware", "rollout", "set", "--add-batch", writeBatch(t, dir, "ota.csv", group))
	require.NoError(t, err)
	assert.Equal(t, []string{"succeeded", "succeeded", "succeeded", "succeeded"}, outcomes(update(t, group)), "группа OTA")
	_, err = cli(t, "firmware", "rollout", "set", "--add-batch", writeBatch(t, dir, "rest.csv", rest))
	require.NoError(t, err)
	assert.Equal(t, []string{"succeeded", "succeeded", "succeeded"}, outcomes(update(t, rest)))
	out, err = cli(t, "firmware", "rollout", "status")
	require.NoError(t, err)
	assert.Contains(t, out, "devices.SUCCEEDED: 8")
	assert.Contains(t, out, "secure_version: 1 (выкачено: 1)")
	_, err = cli(t, "firmware", "rollout", "complete")
	require.NoError(t, err)
	for _, d := range devs {
		require.Equal(t, "0.4.0", d.state.Version, d.serial)
	}

	// 3. Повышение secure_version — только с подтверждением.
	all := writeBatch(t, dir, "all.csv", devs)
	_, err = cli(t, "firmware", "publish", "--file", writeSigned(t, dir, "0.5.0", 2, 0))
	require.NoError(t, err)
	_, err = cli(t, "firmware", "rollout", "start", "--version", "0.5.0", "--batch", all, "--key-digests", digests)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "повторите с подтверждением 2")
	out, err = cli(t, "firmware", "rollout", "start", "--version", "0.5.0", "--batch", all, "--key-digests", digests,
		"--confirm-secure-version", "2", "--max-failure-percent", "25")
	require.NoError(t, err)
	assert.Contains(t, out, "max_failures: -")
	assert.Contains(t, out, "max_failure_percent: 25")
	update(t, devs)
	for _, d := range devs {
		require.Equal(t, 2, d.state.SecureVersion, "eFuse поднят на %s", d.serial)
	}
	_, err = cli(t, "firmware", "rollout", "complete")
	require.NoError(t, err)
	_, err = cli(t, "firmware", "rollout", "start", "--version", "0.4.0", "--batch", all)
	require.Error(t, err, "понижение secure_version не выкатывается")
	assert.Contains(t, err.Error(), "повышение необратимо")

	// 4. Ключ подписи, которого нет в устройствах партии.
	_, err = cli(t, "firmware", "publish", "--file", writeSigned(t, dir, "0.6.0", 2, 1))
	require.NoError(t, err, "сервер доверяет ключу 1")
	_, err = cli(t, "firmware", "rollout", "start", "--version", "0.6.0", "--batch", all, "--key-digests", k0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "не выжженным в устройствах партии")

	// 5. Неисправный выпуск останавливается по доле отказов: первый отказ
	// при 2 успехах — 33 % ≤ 40 %, второй — 2 из 4, 50 % > 40 %; оставшиеся
	// устройства образа не получают.
	_, err = cli(t, "firmware", "rollout", "start", "--version", "0.6.0", "--batch", all, "--key-digests", digests,
		"--max-failure-percent", "40")
	require.NoError(t, err)
	devs[2].state.Fault, devs[3].state.Fault = sim.FaultSelfTest, sim.FaultSelfTest
	got := outcomes(update(t, devs))
	assert.Equal(t, []string{"succeeded", "succeeded", "rolledBack", "rolledBack", "-", "-", "-", "-"}, got)
	out, err = cli(t, "firmware", "rollout", "status")
	require.NoError(t, err)
	assert.Contains(t, out, "state: PAUSED")
	assert.Contains(t, out, "pause_reason: FAILURE_THRESHOLD")
	assert.Contains(t, out, "failures: 2/-")
	assert.Equal(t, "0.5.0", devs[2].state.Version, "откат — прежний выпуск")
	assert.Equal(t, "0.5.0", devs[7].state.Version, "остановленный выкат не дошёл до остальных")
	_, err = cli(t, "firmware", "rollout", "cancel")
	require.NoError(t, err)

	// 6. Этап rest процедуры (deploy/ota/pilot.sh): выкат начат с порогом
	// отказов 1, пополнение группы снимает его и ставит порог доли —
	// первый отказ (1 из 3, 33 % ≤ 40 %) выкат не останавливает.
	_, err = cli(t, "firmware", "publish", "--file", writeSigned(t, dir, "0.7.0", 2, 0))
	require.NoError(t, err)
	out, err = cli(t, "firmware", "rollout", "start", "--version", "0.7.0", "--batch", writeBatch(t, dir, "sample2.csv", sample),
		"--key-digests", digests)
	require.NoError(t, err)
	assert.Contains(t, out, "max_failures: 1")
	assert.Equal(t, []string{"succeeded"}, outcomes(update(t, sample)))
	out, err = cli(t, "firmware", "rollout", "set", "--add-batch", writeBatch(t, dir, "rest2.csv", devs[1:]),
		"--no-failure-limit", "--max-failure-percent", "40")
	require.NoError(t, err)
	assert.Contains(t, out, "max_failures: -")
	assert.Contains(t, out, "max_failure_percent: 40")
	devs[3].state.Fault = sim.FaultNone
	assert.Equal(t, []string{"succeeded", "rolledBack", "succeeded", "succeeded", "succeeded", "succeeded", "succeeded"},
		outcomes(update(t, devs[1:])))
	out, err = cli(t, "firmware", "rollout", "status")
	require.NoError(t, err)
	assert.Contains(t, out, "state: RUNNING")
	assert.Contains(t, out, "failures: 1/-")
}
