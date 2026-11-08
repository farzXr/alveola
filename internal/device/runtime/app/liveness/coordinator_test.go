package liveness

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/runtime/domain"
	"alveola/internal/platform/clock"
)

// fakeLease — состав, который задаёт тест; номер растёт при смене.
type fakeLease struct {
	m   Membership
	err error
}

func (f *fakeLease) Renew(context.Context, string, time.Time, time.Duration) (Membership, error) {
	return f.m, f.err
}

func (f *fakeLease) Leave(context.Context, string, time.Time) error { return nil }

func (f *fakeLease) set(members ...string) { f.m = Membership{Epoch: f.m.Epoch + 1, Members: members} }

var t0 = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

// Шарды делятся между участниками без пересечений и без пропусков при
// любом порядке состава; не участник шардов не получает.
func TestAssign_PartitionsAllShards(t *testing.T) {
	t.Parallel()
	for _, members := range [][]string{{"a"}, {"b", "a"}, {"c", "a", "b"}, {"a", "b", "c", "d", "e"}} {
		seen := map[int]string{}
		for _, m := range members {
			for _, s := range Assign(members, m) {
				prev, dup := seen[s]
				require.False(t, dup, "шард %d у %s и %s", s, prev, m)
				seen[s] = m
			}
		}
		assert.Len(t, seen, domain.ShardCount, "состав %v", members)
	}
	assert.Equal(t, Assign([]string{"b", "a"}, "a"), Assign([]string{"a", "b"}, "a"), "порядок состава не важен")
	assert.Empty(t, Assign([]string{"a", "b"}, "x"))
}

// До первого прочитанного состава — все шарды без номера: отказ
// координатора не останавливает обход.
func TestCoordinator_BeforeRefreshAllShards(t *testing.T) {
	t.Parallel()
	c := NewCoordinator(&fakeLease{err: errors.New("redis недоступен")}, "a", clock.NewFake(t0), nil)
	require.Error(t, c.Refresh(t.Context()))
	shards, fence := c.Shards()
	assert.Len(t, shards, domain.ShardCount)
	assert.Zero(t, fence)
}

// После входа второй реплики отданные шарды обходятся ещё HandoverGrace
// (шард дважды, а не ни разу), затем снимаются; номер — номер состава.
func TestCoordinator_HandoverGrace(t *testing.T) {
	t.Parallel()
	clk := clock.NewFake(t0)
	l := &fakeLease{}
	l.set("a")
	c := NewCoordinator(l, "a", clk, nil)
	require.NoError(t, c.Refresh(t.Context()))
	shards, fence := c.Shards()
	assert.Len(t, shards, domain.ShardCount)
	assert.Equal(t, int64(1), fence)

	l.set("a", "b")
	require.NoError(t, c.Refresh(t.Context()))
	shards, fence = c.Shards()
	assert.Len(t, shards, domain.ShardCount, "отданные шарды ещё в льготном периоде")
	assert.Equal(t, int64(2), fence)

	clk.Advance(HandoverGrace)
	require.NoError(t, c.Refresh(t.Context()))
	shards, _ = c.Shards()
	assert.Equal(t, Assign([]string{"a", "b"}, "a"), shards)

	// Прежний состав прочитан снова: льготного периода нет, шарды свои.
	l.set("a")
	require.NoError(t, c.Refresh(t.Context()))
	shards, _ = c.Shards()
	assert.Len(t, shards, domain.ShardCount)
}

// Отказ хранилища по номеру снимает шард до следующего чтения состава;
// отказ чтения оставляет прежнее распределение.
func TestCoordinator_LostAndStaleRead(t *testing.T) {
	t.Parallel()
	l := &fakeLease{}
	l.set("a", "b")
	c := NewCoordinator(l, "b", clock.NewFake(t0), nil)
	require.NoError(t, c.Refresh(t.Context()))
	mine, _ := c.Shards()
	require.NotEmpty(t, mine)
	c.Lost(mine[0])
	after, _ := c.Shards()
	assert.NotContains(t, after, mine[0])

	l.err = errors.New("redis недоступен")
	require.Error(t, c.Refresh(t.Context()))
	again, _ := c.Shards()
	assert.Equal(t, after, again, "без нового состава распределение прежнее")

	l.err = nil
	require.NoError(t, c.Refresh(t.Context()))
	restored, _ := c.Shards()
	assert.Equal(t, mine, restored)
}
