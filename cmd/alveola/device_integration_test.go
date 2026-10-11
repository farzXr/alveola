//go:build integration

package main

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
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
