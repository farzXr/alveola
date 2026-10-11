package lease_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/clock"
	"alveola/internal/scheduler/app/lease"
	"alveola/internal/scheduler/app/lease/mocks"
	"alveola/internal/scheduler/domain"
)

var t0 = time.Date(2026, 10, 6, 2, 0, 0, 0, time.UTC)

// Успешный прогон: начало, номер в замыкании, завершение с итогом и
// исход в отчёте.
func TestGuard_SuccessRecordsRun(t *testing.T) {
	t.Parallel()
	runs, obs := mocks.NewRunRepository(t), mocks.NewObserver(t)
	clk := clock.NewFake(t0)
	runs.EXPECT().Begin(mock.Anything, "outbox-cleanup", "pod-1", t0).Return(41, nil).Once()
	runs.EXPECT().Finish(mock.Anything, int64(41), domain.Stats{Items: 7}, t0.Add(time.Second)).Return(nil).Once()
	obs.EXPECT().Observe(mock.Anything, "outbox-cleanup", domain.OutcomeSucceeded, time.Second).Return().Once()

	g := lease.New(runs, "pod-1", clk, obs)
	var got int64
	err := g.WithFence(t.Context(), lease.Job{Name: "outbox-cleanup"}, func(_ context.Context, f lease.Fence) (domain.Stats, error) {
		got = f.Number()
		clk.Advance(time.Second)
		return domain.Stats{Items: 7}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, int64(41), got)
}

// Отказ замыкания — отметка FAILED с причиной и та же ошибка: river
// повторит задание. Область ограждения задания заявки — Key, а метка
// отчёта — Name.
func TestGuard_FailureRecordsCause(t *testing.T) {
	t.Parallel()
	runs, obs := mocks.NewRunRepository(t), mocks.NewObserver(t)
	boom := errors.New("clickhouse недоступен")
	runs.EXPECT().Begin(mock.Anything, "data-export/r1", "pod-1", t0).Return(5, nil).Once()
	runs.EXPECT().Fail(mock.Anything, int64(5), "clickhouse недоступен", t0).Return(nil).Once()
	obs.EXPECT().Observe(mock.Anything, "data-export", domain.OutcomeFailed, time.Duration(0)).Return().Once()

	g := lease.New(runs, "pod-1", clock.NewFake(t0), obs)
	err := g.WithFence(t.Context(), lease.Job{Name: "data-export", Key: "data-export/r1"},
		func(context.Context, lease.Fence) (domain.Stats, error) { return domain.Stats{}, boom })
	require.ErrorIs(t, err, boom)
	assert.False(t, lease.Fenced(err))
}

// Ограждение (10k/02, fencingRule): прогон, после которого в той же
// области начат более новый, получает ErrFenced на проверке перед записью
// во внешнее хранилище — экземпляр узнаёт о потере права из отказа.
func TestFence_StaleRunIsFenced(t *testing.T) {
	t.Parallel()
	runs := mocks.NewRunRepository(t)
	runs.EXPECT().Begin(mock.Anything, "data-deletion/r9", "zombie", t0).Return(10, nil).Once()
	runs.EXPECT().Latest(mock.Anything, "data-deletion/r9").Return(10, nil).Once()
	runs.EXPECT().Latest(mock.Anything, "data-deletion/r9").Return(11, nil).Once()
	runs.EXPECT().Fail(mock.Anything, int64(10), mock.Anything, t0).Return(nil).Once()

	g := lease.New(runs, "zombie", clock.NewFake(t0), nil)
	err := g.WithFence(t.Context(), lease.Job{Name: "data-deletion", Key: "data-deletion/r9"},
		func(ctx context.Context, f lease.Fence) (domain.Stats, error) {
			require.NoError(t, f.Check(ctx), "пока новее прогона нет — запись разрешена")
			return domain.Stats{}, f.Check(ctx)
		})
	require.ErrorIs(t, err, domain.ErrFenced)
	assert.True(t, lease.Fenced(err))
}

// Отказ записи начала — прогон не выполняется вовсе: без номера нечем
// ограждать запись во внешние хранилища.
func TestGuard_BeginFailureSkipsWork(t *testing.T) {
	t.Parallel()
	runs := mocks.NewRunRepository(t)
	runs.EXPECT().Begin(mock.Anything, "outbox-cleanup", "pod-1", t0).Return(0, errors.New("нет соединения")).Once()
	g := lease.New(runs, "pod-1", clock.NewFake(t0), nil)
	called := false
	err := g.WithFence(t.Context(), lease.Job{Name: "outbox-cleanup"}, func(context.Context, lease.Fence) (domain.Stats, error) {
		called = true
		return domain.Stats{}, nil
	})
	require.Error(t, err)
	assert.False(t, called)
}
