//go:build integration

package cache

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/runtime/app/liveness"
	"alveola/internal/device/runtime/domain"
)

// Реплики с одним составом получают один номер; номер растёт при входе,
// истечении аренды и выходе, а продление без смены состава его не меняет.
func TestLease_EpochFollowsMembership(t *testing.T) {
	t.Parallel()
	_, rdb := newStore(t)
	l := NewLease(rdb)
	ctx := t.Context()
	ttl := liveness.LeaseTTL

	a1, err := l.Renew(ctx, "a", t0, ttl)
	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, a1.Members)

	b1, err := l.Renew(ctx, "b", t0.Add(time.Second), ttl)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, b1.Members)
	assert.Greater(t, b1.Epoch, a1.Epoch, "вход участника — новый номер")

	a2, err := l.Renew(ctx, "a", t0.Add(2*time.Second), ttl)
	require.NoError(t, err)
	assert.Equal(t, b1, a2, "тот же состав — тот же номер у обеих реплик")

	// b перестала продлевать аренду: после срока её нет в составе.
	a3, err := l.Renew(ctx, "a", t0.Add(time.Second+ttl+time.Millisecond), ttl)
	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, a3.Members)
	assert.Greater(t, a3.Epoch, a2.Epoch, "истечение аренды — новый номер")

	_, err = l.Renew(ctx, "b", t0.Add(ttl+2*time.Second), ttl)
	require.NoError(t, err)
	require.NoError(t, l.Leave(ctx, "b", t0.Add(ttl+3*time.Second)))
	a4, err := l.Renew(ctx, "a", t0.Add(ttl+4*time.Second), ttl)
	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, a4.Members, "выход снимает участника сразу")
	assert.Greater(t, a4.Epoch, a3.Epoch+1)
}

// Обход с номером меньше виденного по шарду отклоняется без отбора;
// номер 0 — без проверки (обход без координатора).
func TestClaimExpired_Fence(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	ref := domain.DeviceRef{DeviceID: uuid.New(), TenantID: uuid.New(), SiteID: uuid.New()}
	shard := domain.ShardOf(ref.DeviceID)
	require.NoError(t, s.Track(ctx, ref))
	_, _, _, err := s.Heartbeat(ctx, ref.DeviceID, t0, domain.HeartbeatTimeout)
	require.NoError(t, err)

	_, err = s.ClaimExpired(ctx, shard, t0, 10, 5)
	require.NoError(t, err)
	_, err = s.ClaimExpired(ctx, shard, t0.Add(time.Hour), 10, 4)
	require.ErrorIs(t, err, liveness.ErrStaleFence)
	l, _, err := s.Get(ctx, ref.DeviceID)
	require.NoError(t, err)
	assert.Equal(t, domain.StatusOnline, l.Status, "отклонённый обход ничего не отобрал")

	_, err = s.ClaimExpired(ctx, (shard+1)%domain.ShardCount, t0, 10, 4)
	require.NoError(t, err, "номер помнится по шарду")
	got, err := s.ClaimExpired(ctx, shard, t0.Add(time.Hour), 10, 0)
	require.NoError(t, err)
	assert.Len(t, got, 1, "номер 0 — без проверки")
}
