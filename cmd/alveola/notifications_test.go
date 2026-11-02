package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
)

// Модуль выделен: потоков модуля в процессе нет, а без Kafka сервис не получил
// бы событий — отказ запуска, а не молчаливая потеря оповещений (R2.5.2).
func TestNotificationsRemote(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Services: config.Services{Notifications: "notification:8090"}}
	_, _, err := newNotificationPort(cfg, nil, nil, nil)
	require.ErrorIs(t, err, errNotificationsNeedKafka)

	jobs, closeJobs, err := newNotificationJobs(cfg, nil, nil)
	require.NoError(t, err)
	closeJobs()
	assert.Nil(t, jobs, "очереди в процессе нет")
	require.NoError(t, jobs.Run(t.Context()), "Run с nil не держит группу и не падает")
	sender, err := newEmail(cfg, nil)
	require.NoError(t, err)
	assert.Nil(t, sender)
}
