package leader

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"
)

// counting — Runner, который считает одновременно работающих и ждёт
// отмены.
type counting struct {
	active, max *atomic.Int32
	runs        atomic.Int32
}

func (c *counting) Run(ctx context.Context) error {
	c.runs.Add(1)
	n := c.active.Add(1)
	for {
		m := c.max.Load()
		if n <= m || c.max.CompareAndSwap(m, n) {
			break
		}
	}
	<-ctx.Done()
	time.Sleep(50 * time.Millisecond) // дорабатывает после отмены
	c.active.Add(-1)
	return nil
}

// opts — короткие сроки теста. Срок аренды хранится в объекте Lease в
// целых секундах (leaseDurationSeconds), поэтому не меньше секунды.
func opts(id string) Options {
	return Options{Namespace: "scheduler", Name: "scheduler", Identity: id,
		LeaseDuration: 2 * time.Second, RenewDeadline: time.Second, RetryPeriod: 200 * time.Millisecond}
}

// Две реплики на одной аренде: работает одна; после остановки лидера
// аренду по истечении срока берёт вторая, и одновременно они не работают.
func TestElector_OneActiveReplica(t *testing.T) {
	t.Parallel()
	client := fake.NewClientset()
	var active, maxActive atomic.Int32
	a := &counting{active: &active, max: &maxActive}
	b := &counting{active: &active, max: &maxActive}
	ea, err := New(client, opts("a"), a)
	require.NoError(t, err)
	eb, err := New(client, opts("b"), b)
	require.NoError(t, err)

	ctxA, stopA := context.WithCancel(t.Context())
	ctxB, stopB := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); assert.NoError(t, ea.Run(ctxA)) }()
	require.Eventually(t, ea.Leading, 5*time.Second, 20*time.Millisecond)
	go func() { defer wg.Done(); assert.NoError(t, eb.Run(ctxB)) }()

	time.Sleep(3 * time.Second) // несколько продлений: вторая реплика ждёт
	assert.False(t, eb.Leading())
	assert.Equal(t, int32(0), b.runs.Load())

	stopA()
	require.Eventually(t, eb.Leading, 10*time.Second, 20*time.Millisecond)
	assert.Equal(t, int32(1), b.runs.Load())
	stopB()
	wg.Wait()
	assert.Equal(t, int32(1), maxActive.Load(), "две реплики работали одновременно")
	assert.False(t, ea.Leading())
}

// Остановка до получения аренды: Run возвращается без запуска Runner.
func TestElector_StopWhileWaiting(t *testing.T) {
	t.Parallel()
	client := fake.NewClientset()
	var active, maxActive atomic.Int32
	holder := &counting{active: &active, max: &maxActive}
	waiter := &counting{active: &active, max: &maxActive}
	eh, err := New(client, opts("holder"), holder)
	require.NoError(t, err)
	ew, err := New(client, opts("waiter"), waiter)
	require.NoError(t, err)

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() { _ = eh.Run(ctx) }() //nolint:errcheck // остановка теста
	require.Eventually(t, eh.Leading, 5*time.Second, 20*time.Millisecond)

	wctx, wstop := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer wstop()
	require.NoError(t, ew.Run(wctx))
	assert.Equal(t, int32(0), waiter.runs.Load())
}

func TestNew_RequiresLease(t *testing.T) {
	t.Parallel()
	_, err := New(fake.NewClientset(), Options{Namespace: "scheduler", Identity: "a"}, &counting{})
	require.Error(t, err)
}
