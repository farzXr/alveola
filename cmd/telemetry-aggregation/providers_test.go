package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
)

// Без адресов модулей и слушателя сервис не ответил бы ни на один вызов:
// отказ запуска, а не 503 на каждом.
func TestProviders_RefuseWhatCannotWork(t *testing.T) {
	t.Parallel()
	_, _, err := newTenants(config.Config{})
	require.ErrorIs(t, err, errNoTenant)
	_, _, err = newDevices(config.Config{})
	require.ErrorIs(t, err, errNoDevices)
	_, _, err = newMonitoring(config.Config{})
	require.ErrorIs(t, err, errNoMonitoring)
	_, err = newGRPCServer(config.Config{}, nil, nil)
	assert.ErrorIs(t, err, errNoGRPC)
}
