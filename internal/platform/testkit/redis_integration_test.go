//go:build integration

package testkit_test

import (
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Тест получает пустую логическую базу Redis; ключи одной базы не видны
// в другой.
func TestRedis_DatabasePerTest(t *testing.T) {
	t.Parallel()
	first := testkit.Redis(t)
	second := testkit.Redis(t)
	require.NotEqual(t, first.DB, second.DB)

	a := redis.NewClient(first.Options())
	t.Cleanup(func() { assert.NoError(t, a.Close()) })
	b := redis.NewClient(second.Options())
	t.Cleanup(func() { assert.NoError(t, b.Close()) })

	size, err := a.DBSize(t.Context()).Result()
	require.NoError(t, err)
	assert.Zero(t, size, "база выдаётся пустой")

	require.NoError(t, a.Set(t.Context(), "session:probe", "1", 0).Err())
	v, err := a.Get(t.Context(), "session:probe").Result()
	require.NoError(t, err)
	assert.Equal(t, "1", v)

	_, err = b.Get(t.Context(), "session:probe").Result()
	assert.ErrorIs(t, err, redis.Nil, "ключ первой базы не виден во второй")
}
