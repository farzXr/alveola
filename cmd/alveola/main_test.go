package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
