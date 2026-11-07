package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
)

// Сервис не запускается там, где работал бы молча неверно: на внутрипроцессной
// шине он не получил бы ни одного показания, без реестра устройств не
// разрешил бы ни одного.
func TestProviders_RefuseWhatCannotWork(t *testing.T) {
	t.Parallel()
	_, err := newBus(config.Config{}, nil, nil, nil, nil)
	require.ErrorIs(t, err, errNoKafka)
	_, _, err = newDevices(config.Config{})
	require.ErrorIs(t, err, errNoDevices)
	assert.Empty(t, newGRPCServer(config.Config{GRPC: config.GRPC{Addr: ":8090"}}, nil).Addr(),
		"у конвейера нет входящего контракта")
}
