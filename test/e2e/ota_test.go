//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/csv"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

// tryCLI — служебная подкоманда, отказ которой допустим (отмена выката,
// которого может не быть).
func (c config) tryCLI(t *testing.T, args ...string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	// #nosec G204 -- команда задаёт оператор стенда (E2E_CLI), аргументы — константы теста
	cmd := exec.CommandContext(ctx, c.CLI[0], append(c.CLI[1:], args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, stderr.String())
	}
	return nil
}

// firmwareKey — закрытый ключ подписи выпусков стенда (E2E_FIRMWARE_KEY:
// в dev — deploy/compose/firmware/sb-key-0.pem, make dev-firmware-keys);
// его открытый ключ — в firmware.signing_keys_file приложения стенда.
func firmwareKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	path := os.Getenv("E2E_FIRMWARE_KEY")
	if path == "" {
		t.Skip("E2E_FIRMWARE_KEY не задан: выкат прошивки на стенде проверяется ключом подписи стенда " +
			"(в staging ключи подписи офлайн — процедура R1.8.5 выполняется на партии)")
	}
	// #nosec G703 -- путь к ключу задаёт оператор стенда (E2E_FIRMWARE_KEY), как E2E_CLI
	raw, err := os.ReadFile(filepath.Clean(path))
	require.NoError(t, err)
	block, _ := pem.Decode(raw)
	require.NotNil(t, block, "E2E_FIRMWARE_KEY: PEM")
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	}
	require.NoError(t, err, "E2E_FIRMWARE_KEY: ключ RSA")
	k, ok := key.(*rsa.PrivateKey)
	require.True(t, ok, "E2E_FIRMWARE_KEY: ключ RSA-3072")
	return k
}

var secureVersionRe = regexp.MustCompile(`secure_version=(\d+)`)

// R1.8.5 на стенде: процедура выката на партию — партия из пяти
// эмулированных устройств (test/devicesim/sim, логика прошивки) с
// первичным выпуском сертификата на точке входа устройств; выпуск
// подписан ключом стенда, ключ сверяется с выжженным в устройствах;
// устройство-образец, затем остальные файлом партии; следующий выпуск с
// неисправностью у двух устройств останавливается сам по доле отказов.
// Версии выпусков — от текущего времени (стенд переиспользуется, версия
// нового выпуска обязана быть выше опубликованных), secure_version — не
// выше уже опубликованного: повышение необратимо и проверяется
// интеграционным тестом TestServe_R185_PilotRollout, а не на стенде.
func TestE2E_OTAPilotRollout(t *testing.T) {
	cfg := loadConfig(t)
	key := firmwareKey(t)
	digest, err := domain.KeyDigest(&key.PublicKey)
	require.NoError(t, err)

	sv := domain.FactorySecureVersion
	for _, m := range secureVersionRe.FindAllStringSubmatch(cfg.cli(t, "", "firmware", "releases"), -1) {
		if n, _ := strconv.Atoi(m[1]); n > sv { //nolint:errcheck // шаблон — только цифры
			sv = n
		}
	}
	// Выкат прежнего прогона, если он остался активным.
	if err := cfg.tryCLI(t, "firmware", "rollout", "cancel"); err != nil {
		t.Logf("активного выката нет: %v", err)
	}

	run := strings.ToUpper(uuid.NewString()[:6])
	lines := []string{"serial_number"}
	for i := range 5 {
		lines = append(lines, fmt.Sprintf("E2E-OTA-%s-%d", run, i))
	}
	codes := cfg.cli(t, strings.Join(lines, "\n")+"\n", "device", "import", "--file", "/dev/stdin")
	rows, err := csv.NewReader(strings.NewReader(codes)).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 6)
	var devs []*sim.Device
	var cfgs []sim.OTAConfig
	for _, row := range rows[1:] {
		op := cfg.bootstrap(t, row[1], row[0])
		cfgs = append(cfgs, sim.OTAConfig{URL: cfg.DeviceURL, ServerName: cfg.DeviceServerName, Roots: cfg.serverRoots(t),
			Certificate: op.Certificate})
		devs = append(devs, &sim.Device{Version: "1.0.0", SecureVersion: sv, BurnedKeyDigests: []string{digest}})
	}
	// Компонент версии — не больше шести цифр (domain.ParseVersion): день
	// от 2026-01-01 и минута дня, обе версии прогона выше прежних.
	now := time.Now().UTC()
	day, minute := int(now.Sub(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)).Hours()/24), now.Hour()*60+now.Minute()
	v1, v2 := fmt.Sprintf("1.%d.%d", day, 2*minute), fmt.Sprintf("1.%d.%d", day, 2*minute+1)
	image := func(v string) string {
		return string(testkit.SignFirmware(t, testkit.FirmwareImage{Version: v, SecureVersion: uint32(sv)}.Build(), key)) // #nosec G115 -- secure_version 0–16
	}
	update := func(i int) sim.OTAResult {
		ctx, cancel := context.WithTimeout(t.Context(), cfg.Wait)
		defer cancel()
		res, err := sim.Update(ctx, cfgs[i], devs[i])
		require.NoError(t, err)
		return res
	}
	batch := func(idx ...int) string {
		out := []string{"serial_number"}
		for _, i := range idx {
			out = append(out, rows[i+1][0])
		}
		return strings.Join(out, "\n") + "\n"
	}

	out := cfg.cli(t, image(v1), "firmware", "publish", "--file", "/dev/stdin")
	assert.Contains(t, out, "signer_key_digest: "+digest)
	cfg.cli(t, batch(0), "firmware", "rollout", "start", "--version", v1, "--batch", "/dev/stdin", "--key-digests", digest)
	assert.Equal(t, domain.OutcomeSucceeded, update(0).Outcome, "устройство-образец")
	assert.False(t, update(1).Offered, "остальным — после образца")
	cfg.cli(t, batch(1, 2, 3, 4), "firmware", "rollout", "set", "--add-batch", "/dev/stdin")
	for i := 1; i < 5; i++ {
		assert.Equal(t, domain.OutcomeSucceeded, update(i).Outcome, rows[i+1][0])
	}
	assert.Contains(t, cfg.cli(t, "", "firmware", "rollout", "status"), "devices.SUCCEEDED: 5")
	cfg.cli(t, "", "firmware", "rollout", "complete")

	cfg.cli(t, image(v2), "firmware", "publish", "--file", "/dev/stdin")
	cfg.cli(t, batch(0, 1, 2, 3, 4), "firmware", "rollout", "start", "--version", v2, "--batch", "/dev/stdin",
		"--key-digests", digest, "--max-failure-percent", "40")
	devs[2].Fault, devs[3].Fault = sim.FaultSelfTest, sim.FaultSelfTest
	var got []domain.Outcome
	for i := range 5 {
		got = append(got, update(i).Outcome)
	}
	assert.Equal(t, []domain.Outcome{domain.OutcomeSucceeded, domain.OutcomeSucceeded, domain.OutcomeRolledBack,
		domain.OutcomeRolledBack, ""}, got, "остановка по доле отказов: 2 из 4 > 40 %")
	status := cfg.cli(t, "", "firmware", "rollout", "status")
	assert.Contains(t, status, "pause_reason: FAILURE_THRESHOLD")
	assert.Equal(t, v1, devs[4].Version)
	cfg.cli(t, "", "firmware", "rollout", "cancel")
}
