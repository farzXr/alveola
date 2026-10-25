package cleanup_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/scheduler/app/cleanup"
)

// purgerFunc — ActivityPurger из функции.
type purgerFunc func(ctx context.Context, limit int) (int64, error)

func (f purgerFunc) DeleteExpired(ctx context.Context, limit int) (int64, error) {
	return f(ctx, limit)
}

// Журнал действий организаций очищается пакетами BatchSize, пока пакет
// полон; отказ прерывает задание, удалённое до отказа учтено.
func TestActivity_DeletesInBatches(t *testing.T) {
	t.Parallel()
	batches := []int64{cleanup.BatchSize, cleanup.BatchSize, 7}
	calls := 0
	stats, err := cleanup.NewActivity(purgerFunc(func(_ context.Context, limit int) (int64, error) {
		assert.Equal(t, cleanup.BatchSize, limit)
		n := batches[calls]
		calls++
		return n, nil
	})).Run(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 3, calls)
	assert.Equal(t, int64(2*cleanup.BatchSize+7), stats.Items)

	boom := errors.New("база недоступна")
	calls = 0
	stats, err = cleanup.NewActivity(purgerFunc(func(context.Context, int) (int64, error) {
		calls++
		if calls == 2 {
			return 0, boom
		}
		return cleanup.BatchSize, nil
	})).Run(t.Context())
	require.ErrorIs(t, err, boom)
	assert.Equal(t, int64(cleanup.BatchSize), stats.Items)
}
