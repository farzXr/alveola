package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	identityassembly "alveola/internal/device/identity/adapter/assembly"
	provisioningassembly "alveola/internal/device/provisioning/adapter/assembly"
	"alveola/internal/platform/config"
)

// Сервис не запускается там, где работал бы молча неверно или не ответил
// бы ни на один вызов: без шины Kafka, без адреса Tenant, без слушателя
// gRPC.
func TestProviders_RefuseWhatCannotWork(t *testing.T) {
	t.Parallel()
	_, err := newBus(config.Config{}, nil, nil, nil, nil)
	require.ErrorIs(t, err, errNoKafka)
	_, _, err = newTenants(config.Config{})
	require.ErrorIs(t, err, errNoTenant)
	_, err = newGRPCServer(config.Config{}, nil, nil, provisioningassembly.Provisioning{}, nil)
	assert.ErrorIs(t, err, errNoGRPC)
}

// Подписки получают принципал своего контекста (kafka-users.yaml): отзыв
// по привязке — Device Provisioning, остальное — Device Identity; чужой
// префикс принципала не получает.
func TestConsumerPrincipal(t *testing.T) {
	t.Parallel()
	for consumer, want := range map[string]string{
		"provisioning.revocations": identityassembly.ProvisioningPrincipal,
		"device.compromised":       identityassembly.KafkaPrincipal,
		"device.tenant-status":     identityassembly.KafkaPrincipal,
	} {
		got, ok := consumerPrincipal(consumer)
		assert.True(t, ok, consumer)
		assert.Equal(t, want, got, consumer)
	}
	_, ok := consumerPrincipal("tenant.device-usage")
	assert.False(t, ok)
}
