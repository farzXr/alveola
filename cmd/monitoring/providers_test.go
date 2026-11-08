package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
)

// Сервис не запускается там, где работал бы молча неверно или не ответил
// бы ни на один вызов: без шины Kafka, без адресов Tenant и Device
// Identity, без слушателя gRPC.
func TestProviders_RefuseWhatCannotWork(t *testing.T) {
	t.Parallel()
	_, err := newBus(config.Config{}, nil, nil, nil, nil)
	require.ErrorIs(t, err, errNoKafka)
	_, _, err = newTenants(config.Config{})
	require.ErrorIs(t, err, errNoTenant)
	_, _, err = newDevices(config.Config{})
	require.ErrorIs(t, err, errNoDevices)
	_, err = newGRPCServer(config.Config{}, nil, nil)
	assert.ErrorIs(t, err, errNoGRPC)
}
