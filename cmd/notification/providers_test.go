package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
)

// Сервис не запускается там, где работал бы молча неверно: на внутрипроцессной
// шине он не получил бы ни одного события, а встроенной авторизации нужны
// таблицы модуля tenant, которых пользователю сервиса не видно.
func TestProviders_RefuseWhatCannotWork(t *testing.T) {
	t.Parallel()
	_, err := newBus(config.Config{}, nil, nil, nil, nil)
	require.ErrorIs(t, err, errNoKafka)
	_, err = newAuthorizer(config.Config{Authz: config.Authz{Engine: "embedded"}}, nil)
	require.ErrorIs(t, err, errNoPermify)
	_, _, err = newTenants(config.Config{})
	assert.ErrorIs(t, err, errNoTenant)
}
