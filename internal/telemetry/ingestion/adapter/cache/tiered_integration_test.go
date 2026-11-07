//go:build integration

package cache

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/telemetry/ingestion/app/validate"
)

// Два уровня (R2.5.3): запись попадает в оба; чтение — из процессного,
// пока он не сброшен; промах процессного берётся из Redis и переносится
// в процессный.
func TestTiered_Levels(t *testing.T) {
	t.Parallel()
	rdb := newRedis(t)
	l2 := NewResolutions(rdb)
	l1 := NewLocal(LocalTTL, 100)
	c := NewTiered(l1, l2)
	ctx := t.Context()
	id, other := uuid.New(), uuid.New()

	ok, err := c.Put(ctx, id, valid(uuid.New(), 1))
	require.NoError(t, err)
	require.True(t, ok)
	_, ok = l1.Get(id)
	assert.True(t, ok, "процессный уровень записан")

	// Общий уровень сброшен (подписчик группы), процессный ещё держит
	// запись — до своей рассылки или срока.
	_, err = l2.Invalidate(ctx, id, 2)
	require.NoError(t, err)
	_, ok, err = c.Get(ctx, id)
	require.NoError(t, err)
	assert.True(t, ok)
	l1.Invalidate(id, 2)
	_, ok, err = c.Get(ctx, id)
	require.NoError(t, err)
	assert.False(t, ok, "оба уровня сброшены")

	// Запись только в Redis (другая реплика) переносится в процессный.
	_, err = l2.Put(ctx, other, valid(uuid.New(), 1))
	require.NoError(t, err)
	_, ok, err = c.Get(ctx, other)
	require.NoError(t, err)
	assert.True(t, ok)
	_, ok = l1.Get(other)
	assert.True(t, ok, "перенесено в процессный уровень")

	// Отвергнутая общим уровнем запись в процессный не попадает.
	ok, err = c.Put(ctx, id, valid(uuid.New(), 1))
	require.NoError(t, err)
	assert.False(t, ok)
	_, ok = l1.Get(id)
	assert.False(t, ok)
}

// Чтение пачкой: промахи процессного уровня — одним конвейером Redis;
// маркеры и отсутствующие записи — промах.
func TestTiered_GetMany(t *testing.T) {
	t.Parallel()
	rdb := newRedis(t)
	l2 := NewResolutions(rdb)
	c := NewTiered(NewLocal(LocalTTL, 100), l2)
	ctx := t.Context()
	inL1, inL2, tomb, missing := uuid.New(), uuid.New(), uuid.New(), uuid.New()

	_, err := c.Put(ctx, inL1, valid(uuid.New(), 1))
	require.NoError(t, err)
	_, err = l2.Put(ctx, inL2, validate.Resolution{Valid: false, BindingGeneration: 1, CacheTTL: time.Minute})
	require.NoError(t, err)
	_, err = l2.Invalidate(ctx, tomb, 3)
	require.NoError(t, err)

	got, err := c.GetMany(ctx, []uuid.UUID{inL1, inL2, tomb, missing})
	require.NoError(t, err)
	assert.Len(t, got, 2)
	assert.Contains(t, got, inL1)
	assert.Contains(t, got, inL2)
	assert.False(t, got[inL2].Valid, "отрицательный результат — тоже запись")
}
