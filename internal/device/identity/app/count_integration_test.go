//go:build integration

package app_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/app/registry"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
)

// CountDevices (R0.4.12): занятое для отчёта об использовании — только
// привязанные устройства своей организации (у каждой организации
// фикстуры уже одно); устройства другой организации не считаются,
// неизвестная организация — ноль, без организации — 422.
func TestCountDevices(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	for _, serial := range []string{"SN-CNT-1", "SN-CNT-2"} {
		_, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: e.tenants.A.ID, Serial: serial})
		require.NoError(t, err)
	}
	for tenant, want := range map[uuid.UUID]int32{e.tenants.A.ID: 3, e.tenants.B.ID: 1, uuid.New(): 0} {
		got, err := e.devices.CountDevices(ctx, port.CountDevicesRequest{TenantID: tenant})
		require.NoError(t, err)
		assert.Equal(t, want, got.BoundCount, tenant)
	}
	_, err := e.devices.CountDevices(ctx, port.CountDevicesRequest{})
	assert.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
}
