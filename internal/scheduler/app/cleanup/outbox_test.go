package cleanup_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/outbox"
	"alveola/internal/scheduler/app/cleanup"
	"alveola/internal/scheduler/app/cleanup/mocks"
)

var now = time.Date(2026, 10, 6, 2, 0, 0, 0, time.UTC)

// Горизонт — неделя назад; таблица очищается пакетами, пока пакет полон;
// неполный пакет — таблица исчерпана, очередь следующей.
func TestService_DeletesInBatchesUntilExhausted(t *testing.T) {
	t.Parallel()
	p := mocks.NewPurger(t)
	before := now.Add(-cleanup.OutboxRetention)
	p.EXPECT().DeletePublished(mock.Anything, outbox.Table("tenants"), before, cleanup.BatchSize).Return(cleanup.BatchSize, nil).Twice()
	p.EXPECT().DeletePublished(mock.Anything, outbox.Table("tenants"), before, cleanup.BatchSize).Return(12, nil).Once()
	p.EXPECT().DeletePublished(mock.Anything, outbox.Table("ingestion"), before, cleanup.BatchSize).Return(0, nil).Once()

	stats, err := cleanup.New(p, []outbox.Table{"tenants", "ingestion"}, clock.NewFake(now)).Run(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(2*cleanup.BatchSize+12), stats.Items)
	assert.Equal(t, 7*24*time.Hour, cleanup.OutboxRetention)
}

// Отказ таблицы — задание прерывается с ошибкой (river повторит его), а
// удалённое до отказа уже учтено: повтор идемпотентен по горизонту.
func TestService_StopsOnError(t *testing.T) {
	t.Parallel()
	p := mocks.NewPurger(t)
	p.EXPECT().DeletePublished(mock.Anything, outbox.Table("tenants"), mock.Anything, cleanup.BatchSize).Return(3, nil).Once()
	p.EXPECT().DeletePublished(mock.Anything, outbox.Table("devices"), mock.Anything, cleanup.BatchSize).
		Return(0, errors.New("нет прав")).Once()

	stats, err := cleanup.New(p, []outbox.Table{"tenants", "devices", "rules"}, clock.NewFake(now)).Run(t.Context())
	require.Error(t, err)
	assert.Equal(t, int64(3), stats.Items)
}

// Перечень по умолчанию — все исходящие таблицы модулей на R1.
func TestOutboxTables(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []outbox.Table{"tenants", "devices", "rules", "ingestion", "runtime"}, cleanup.OutboxTables)
}
