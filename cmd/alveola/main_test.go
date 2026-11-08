package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/push"
	"alveola/internal/platform/config"
)

func TestRun_Version(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	require.NoError(t, run(t.Context(), []string{"version"}, &out))
	assert.Equal(t, "alveola dev\n", out.String())
}

func TestRun_UnknownSubcommand(t *testing.T) {
	t.Parallel()
	err := run(t.Context(), []string{"frobnicate"}, &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `неизвестная подкоманда "frobnicate"`)
}

func TestRun_ServeRejectsExtraArgs(t *testing.T) {
	t.Parallel()
	err := run(t.Context(), []string{"serve", "now"}, &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "лишние аргументы")
}

func TestRun_MigrateUsage(t *testing.T) {
	t.Parallel()
	err := run(t.Context(), []string{"migrate"}, &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "alveola migrate up|down|status")
}

func TestRun_TenantUsage(t *testing.T) {
	t.Parallel()
	err := run(t.Context(), []string{"tenant"}, &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "alveola tenant create --name")
}

func TestRun_DeviceUsage(t *testing.T) {
	t.Parallel()
	err := run(t.Context(), []string{"device"}, &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "alveola device register --tenant")
}

func TestRun_OutboxPublisherUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"outbox-publisher"}, {"outbox-publisher", "rules"}} {
		err := run(t.Context(), args, &bytes.Buffer{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "alveola outbox-publisher tenant|device")
	}
}

// alveola webpush keys (R0.8.6): пара ключей VAPID строками переменных
// окружения; публичный ключ соответствует закрытому — адаптер Web Push
// принимает пару.
func TestRun_WebPushKeys(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	require.NoError(t, run(t.Context(), []string{"webpush", "keys"}, &out))
	env := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		k, v, ok := strings.Cut(line, "=")
		require.True(t, ok, line)
		env[k] = v
	}
	_, err := push.New(config.WebPush{VAPIDPublicKey: env["ALVEOLA_WEBPUSH__VAPID_PUBLIC_KEY"],
		VAPIDPrivateKey: config.Secret(env["ALVEOLA_WEBPUSH__VAPID_PRIVATE_KEY"]), Subject: "mailto:ops@alveola.ru"},
		push.Config{})
	require.NoError(t, err)
	require.Error(t, run(t.Context(), []string{"webpush"}, &bytes.Buffer{}))
}

// R2.5.6: модули tenant, identity, admin и планировщик работают в монолите
// только в процессе — любое значение выделенного сервиса ядра отклоняет
// запуск serve, остальные выделенные сервисы — нет.
func TestCoreDetached(t *testing.T) {
	t.Parallel()
	for _, s := range []config.Services{
		{Tenant: "tenant:8090"}, {Identity: "identity:8090"}, {Admin: "admin:8090"}, {Scheduler: true},
	} {
		assert.True(t, coreDetached(s), "%+v", s)
	}
	assert.False(t, coreDetached(config.Services{Devices: "devices:8090", Monitoring: "monitoring:8090",
		Notifications: "notification:8090", TelemetryIngestion: true}))
}
