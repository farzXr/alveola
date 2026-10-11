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

// alveola tenant create создаёт организацию и печатает её tenant_id
// первой строкой; alveola tenant show читает её и пределы тарифа через
// тот же порт port.Tenant (R0.3.1).
func TestRun_TenantCreateAndShow(t *testing.T) {
	setEnv(t)
	var out strings.Builder
	require.NoError(t, run(context.Background(),
		[]string{"tenant", "create", "--name", "Школа № 5", "--plan", "basic"}, &out))
	first, _, _ := strings.Cut(out.String(), "\n")
	idText, ok := strings.CutPrefix(first, "tenant_id: ")
	require.True(t, ok, "первая строка — tenant_id: %q", out.String())
	id, err := uuid.Parse(idText)
	require.NoError(t, err)
	assert.Contains(t, out.String(), "plan: BASIC")
	assert.Contains(t, out.String(), "status: ACTIVE")

	out.Reset()
	require.NoError(t, run(context.Background(), []string{"tenant", "show", "--id", id.String()}, &out))
	assert.Contains(t, out.String(), "name: Школа № 5")
	assert.Contains(t, out.String(), "device_limit: 10")
	assert.Contains(t, out.String(), "history_retention_days: 90")
	assert.Contains(t, out.String(), "available_channels: EMAIL,PUSH")

	err = run(context.Background(), []string{"tenant", "show", "--id", uuid.NewString()}, &out)
	assert.True(t, apperr.Is(err, apperr.NotFound), "несуществующая организация: %v", err)

	err = run(context.Background(), []string{"tenant", "create", "--name", "x", "--plan", "gold"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "неизвестный тариф")
}
