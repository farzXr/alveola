package cache

import (
	"context"
	_ "embed"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"alveola/internal/device/runtime/app/liveness"
)

// Ключи координатора шардов (10h/05).
const (
	membersKey   = "runtime:members"
	membersSig   = "runtime:members:sig"
	membersEpoch = "runtime:members:epoch"
	fencePrefix  = "runtime:fence:"
)

var (
	//go:embed members.lua
	membersSource string

	membersScript = redis.NewScript(membersSource)
)

func fenceKey(shard int) string { return fencePrefix + strconv.Itoa(shard) }

// RedisLease — liveness.LeaseStore на Redis (10h/05, RedisLease): участники
// — сортированное множество со сроком аренды, номер перебалансировки — счётчик,
// растущий при смене состава.
type RedisLease struct {
	c redis.UniversalClient
}

var _ liveness.LeaseStore = (*RedisLease)(nil)

// NewLease возвращает хранилище аренды.
func NewLease(c redis.UniversalClient) *RedisLease { return &RedisLease{c: c} }

// Renew — liveness.LeaseStore.
func (l *RedisLease) Renew(ctx context.Context, node string, now time.Time, ttl time.Duration) (liveness.Membership, error) {
	return l.run(ctx, node, now, ttl.Milliseconds())
}

// Leave — liveness.LeaseStore.
func (l *RedisLease) Leave(ctx context.Context, node string, now time.Time) error {
	_, err := l.run(ctx, node, now, 0)
	return err
}

func (l *RedisLease) run(ctx context.Context, node string, now time.Time, ttl int64) (liveness.Membership, error) {
	res, err := membersScript.Run(ctx, l.c, []string{membersKey, membersSig, membersEpoch},
		now.UnixMilli(), node, ttl).StringSlice()
	if err != nil {
		return liveness.Membership{}, fmt.Errorf("runtime: аренда шардов в Redis: %w", err)
	}
	if len(res) == 0 {
		return liveness.Membership{}, fmt.Errorf("runtime: пустой ответ сценария аренды")
	}
	epoch, err := strconv.ParseInt(res[0], 10, 64)
	if err != nil {
		return liveness.Membership{}, fmt.Errorf("runtime: номер перебалансировки %q: %w", res[0], err)
	}
	return liveness.Membership{Epoch: epoch, Members: res[1:]}, nil
}
