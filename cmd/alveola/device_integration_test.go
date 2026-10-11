//go:build integration

package main

import (
	"context"
	"encoding/csv"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/testkit"
)

// field возвращает значение строки «ключ: значение» вывода подкоманды.
func field(t *testing.T, out, key string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, key+": "); ok {
			return v
		}
	}
	t.Fatalf("в выводе нет %q:\n%s", key, out)
	return ""
}

// Сквозь подкоманды: организация, служебная регистрация устройства в ней
// и разрешение устройства портом конвейера приёма (R0.3.2).
func TestRun_DeviceRegisterAndResolve(t *testing.T) {
	setEnv(t)
	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"tenant", "create", "--name", "Школа"}, &out))
	tenantID := field(t, out.String(), "tenant_id")

	deviceID := uuid.NewString()
	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "register",
		"--tenant", tenantID, "--serial", "ALV-0001", "--id", deviceID}, &out))
	assert.Equal(t, deviceID, field(t, out.String(), "device_id"))
	assert.Equal(t, "BOUND", field(t, out.String(), "status"))
	assert.Equal(t, "TRIAL", field(t, out.String(), "tenant_status"))
	assert.Equal(t, "14", field(t, out.String(), "retention_days"), "срок хранения пробного тарифа")

	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "resolve", "--id", deviceID}, &out))
	assert.Equal(t, "true", field(t, out.String(), "valid"))
	assert.Equal(t, tenantID, field(t, out.String(), "tenant_id"))
	assert.Equal(t, "60", field(t, out.String(), "cache_ttl_seconds"))

	// Повтор серийного номера — конфликт; неизвестная организация — NotFound.
	err := run(ctx, []string{"device", "register", "--tenant", tenantID, "--serial", "ALV-0001"}, &out)
	assert.True(t, apperr.Is(err, apperr.Conflict), "повтор серийного номера: %v", err)
	err = run(ctx, []string{"device", "register", "--tenant", uuid.NewString(), "--serial", "ALV-0002"}, &out)
	assert.True(t, apperr.Is(err, apperr.NotFound), "неизвестная организация: %v", err)

	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "resolve", "--id", uuid.NewString()}, &out))
	assert.Equal(t, "false", field(t, out.String(), "valid"))
	assert.Equal(t, "DEVICE_UNKNOWN", field(t, out.String(), "failure"))
}

// Токен, выпущенный alveola device token, принимается брокером с
// конфигурацией deploy/emqx: устройство подключается и публикует в свой
// топик телеметрии (R0.3.3). Непривязанному устройству токен не
// выпускается.
func TestRun_DeviceTokenConnectsToBroker(t *testing.T) {
	setEnv(t) // задаёт и mqtt.device_token_secret брокера testkit
	broker := testkit.EMQX(t)
	ctx := context.Background()

	var out strings.Builder
	require.NoError(t, run(ctx, []string{"tenant", "create", "--name", "Школа"}, &out))
	tenantID := field(t, out.String(), "tenant_id")
	deviceID := uuid.NewString()
	require.NoError(t, run(ctx, []string{"device", "register", "--tenant", tenantID,
		"--serial", "ALV-TOKEN-1", "--id", deviceID}, &out))

	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "token", "--id", deviceID}, &out))
	assert.Equal(t, deviceID, field(t, out.String(), "client_id"))
	password := field(t, out.String(), "password")
	topic := field(t, out.String(), "telemetry_topic")
	assert.Equal(t, "devices/"+deviceID+"/telemetry", topic)

	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", broker.Addr)
	require.NoError(t, err)
	client := paho.NewClient(paho.ClientConfig{Conn: conn})
	ack, err := client.Connect(t.Context(), &paho.Connect{
		ClientID: deviceID, CleanStart: true, KeepAlive: 30,
		UsernameFlag: true, Username: deviceID, PasswordFlag: true, Password: []byte(password),
	})
	require.NoError(t, err)
	require.Equal(t, byte(0), ack.ReasonCode, "брокер принял токен подкоманды")
	defer func() { assert.NoError(t, client.Disconnect(&paho.Disconnect{})) }()
	resp, err := client.Publish(t.Context(), &paho.Publish{Topic: topic, QoS: 1, Payload: []byte(`{}`)})
	require.NoError(t, err)
	assert.Contains(t, []byte{0x00, 0x10}, resp.ReasonCode, "публикация в свой топик принята")

	err = run(ctx, []string{"device", "token", "--id", uuid.NewString()}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DEVICE_UNKNOWN")
}

// Загрузка партии подкомандой (R0.5.1): устройства заносятся
// непривязанными, коды для печати — в файл кодов с правами 0600, в базе —
// только имитовставка. Повтор той же партии отклоняется целиком, и файл
// кодов при этом не создаётся; без ключа имитовставки загрузка
// невозможна.
func TestRun_DeviceImport(t *testing.T) {
	a := setEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	batchFile := filepath.Join(dir, "batch.csv")
	preset := uuid.NewString()
	require.NoError(t, os.WriteFile(batchFile, []byte("# партия пилота\nserial_number,device_id\nALV-IMP-1,\nALV-IMP-2,"+preset+"\n"), 0o600))
	codesFile := filepath.Join(dir, "codes.csv")

	var out strings.Builder
	require.NoError(t, run(ctx, []string{"device", "import", "--file", batchFile, "--out", codesFile}, &out))
	assert.Equal(t, "2", field(t, out.String(), "загружено устройств"))
	info, err := os.Stat(codesFile)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "коды видны только владельцу файла")

	f, err := os.Open(filepath.Clean(codesFile))
	require.NoError(t, err)
	records, err := csv.NewReader(f).ReadAll()
	require.NoError(t, f.Close())
	require.NoError(t, err)
	require.Len(t, records, 3)
	assert.Equal(t, []string{"serial_number", "device_id", "claim_code"}, records[0])
	assert.Equal(t, "ALV-IMP-2", records[2][0])
	assert.Equal(t, preset, records[2][1])
	assert.Regexp(t, `^[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{5}$`, records[1][2], "код для печати: две группы по пять")

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	for _, rec := range records[1:] {
		var (
			stored string
			hmac   []byte
		)
		require.NoError(t, conn.QueryRow(t.Context(), `
			SELECT row_to_json(c)::text, c.claim_code_hmac FROM devices.device_claims c WHERE device_id = $1`, rec[1]).Scan(&stored, &hmac))
		assert.Len(t, hmac, 32)
		assert.NotContains(t, stored, strings.ReplaceAll(rec[2], "-", ""), "открытого кода в базе нет")

		out.Reset()
		require.NoError(t, run(ctx, []string{"device", "resolve", "--id", rec[1]}, &out))
		assert.Equal(t, "DEVICE_UNBOUND", field(t, out.String(), "failure"), "устройство партии не привязано")
	}

	again := filepath.Join(dir, "codes-again.csv")
	err = run(ctx, []string{"device", "import", "--file", batchFile, "--out", again}, io.Discard)
	assert.True(t, apperr.Is(err, apperr.Conflict), "повтор партии: %v", err)
	_, statErr := os.Stat(again)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "файл кодов несостоявшейся загрузки удалён")

	err = run(ctx, []string{"device", "import", "--file", batchFile, "--out", codesFile}, io.Discard)
	require.ErrorIs(t, err, os.ErrExist, "файл кодов не перезаписывается")

	t.Setenv("ALVEOLA_CRYPTO__HMAC_KEY", "")
	err = run(ctx, []string{"device", "import", "--file", batchFile}, io.Discard)
	require.ErrorContains(t, err, "crypto.hmac_key не задан")
}
