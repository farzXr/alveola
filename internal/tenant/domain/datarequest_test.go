package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var requested = time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)

// Срок заявки организации — 30 дней с подачи (NFR-COMPL-1), состояние —
// PENDING.
func TestNewDataRequest_DueInThirtyDays(t *testing.T) {
	t.Parallel()
	r := NewDataRequest(uuid.New(), uuid.New(), DataRequestExport, uuid.New(), requested)
	assert.Equal(t, DataRequestPending, r.Status)
	assert.Equal(t, requested.Add(30*24*time.Hour), r.DueAt)
	assert.True(t, r.Status.Active())
	assert.False(t, r.Status.Terminal())
}

// Выгрузка: PENDING → IN_PROGRESS → READY (с архивом и сроком) →
// COMPLETED; повтор состояния — без изменений и без ошибки.
func TestDataRequest_ExportLifecycle(t *testing.T) {
	t.Parallel()
	r := NewDataRequest(uuid.New(), uuid.New(), DataRequestExport, uuid.New(), requested)
	changed, err := r.Apply(DataRequestUpdate{Status: DataRequestInProgress}, requested.Add(time.Minute))
	require.NoError(t, err)
	assert.True(t, changed)
	changed, err = r.Apply(DataRequestUpdate{Status: DataRequestInProgress}, requested.Add(2*time.Minute))
	require.NoError(t, err)
	assert.False(t, changed, "повтор того же состояния")

	_, err = r.Apply(DataRequestUpdate{Status: DataRequestReady}, requested.Add(time.Hour))
	require.ErrorIs(t, err, ErrDataRequestTransition, "готовность без архива")
	expires := requested.Add(7 * 24 * time.Hour)
	changed, err = r.Apply(DataRequestUpdate{Status: DataRequestReady, ExportURI: "s3://b/k", ExportExpiresAt: expires},
		requested.Add(time.Hour))
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, "s3://b/k", r.ExportURI)
	assert.Equal(t, requested.Add(time.Hour), r.CompletedAt, "исполнено — в момент готовности")

	changed, err = r.Apply(DataRequestUpdate{Status: DataRequestCompleted}, expires)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, requested.Add(time.Hour), r.CompletedAt, "момент исполнения не сдвигается")
	assert.True(t, r.Status.Terminal())

	_, err = r.Apply(DataRequestUpdate{Status: DataRequestFailed}, expires)
	require.ErrorIs(t, err, ErrDataRequestTransition, "исполненная заявка не меняется")
}

// Готовность — только у выгрузки; удаление исполняется сразу в
// COMPLETED; отказ — с причиной из любого незавершённого состояния.
func TestDataRequest_Transitions(t *testing.T) {
	t.Parallel()
	del := NewDataRequest(uuid.New(), uuid.New(), DataRequestDeletion, uuid.New(), requested)
	_, err := del.Apply(DataRequestUpdate{Status: DataRequestCompleted}, requested)
	require.ErrorIs(t, err, ErrDataRequestTransition, "PENDING → COMPLETED минуя исполнение")
	_, err = del.Apply(DataRequestUpdate{Status: DataRequestInProgress}, requested)
	require.NoError(t, err)
	_, err = del.Apply(DataRequestUpdate{Status: DataRequestReady, ExportURI: "s3://b/k", ExportExpiresAt: requested}, requested)
	require.ErrorIs(t, err, ErrDataRequestTransition, "у удаления готовности не бывает")
	_, err = del.Apply(DataRequestUpdate{Status: DataRequestCompleted}, requested.Add(time.Hour))
	require.NoError(t, err)

	exp := NewDataRequest(uuid.New(), uuid.New(), DataRequestExport, uuid.New(), requested)
	_, err = exp.Apply(DataRequestUpdate{Status: DataRequestInProgress}, requested)
	require.NoError(t, err)
	_, err = exp.Apply(DataRequestUpdate{Status: DataRequestCompleted}, requested)
	require.ErrorIs(t, err, ErrDataRequestTransition, "выгрузка исполняется через READY")
	_, err = exp.Apply(DataRequestUpdate{Status: DataRequestFailed, FailureReason: "нет хранилища"}, requested)
	require.NoError(t, err)
	assert.Equal(t, "нет хранилища", exp.FailureReason)
	assert.False(t, exp.CompletedAt.IsZero())
}

// Шаги саги удаления (R1.5.3): хранятся у заявки на удаление, у
// выгрузки и у завершённой заявки не меняются; исполненное удаление
// обезличивает заявителя; прерванное удаление возобновляется, прерванная
// выгрузка — нет.
func TestDataRequest_DeletionSteps(t *testing.T) {
	t.Parallel()
	steps := []DeletionStep{{Owner: "devices", Status: DeletionStepDone, Attempts: 1}}
	del := NewDataRequest(uuid.New(), uuid.New(), DataRequestDeletion, uuid.New(), requested)
	changed, err := del.Apply(DataRequestUpdate{Status: DataRequestInProgress, Steps: steps}, requested)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, steps, del.Steps)
	changed, err = del.Apply(DataRequestUpdate{Status: DataRequestInProgress, Steps: append(steps,
		DeletionStep{Owner: "telemetry", Status: DeletionStepPending})}, requested)
	require.NoError(t, err)
	assert.True(t, changed, "шаги изменились при том же состоянии")
	assert.Len(t, del.Steps, 2)

	_, err = del.Apply(DataRequestUpdate{Status: DataRequestFailed, FailureReason: "шаг telemetry", Steps: []DeletionStep{
		steps[0], {Owner: "telemetry", Status: DeletionStepFailed, Attempts: 25, FailureReason: "недоступно"}}}, requested)
	require.NoError(t, err)
	_, err = del.Apply(DataRequestUpdate{Status: DataRequestInProgress}, requested.Add(time.Hour))
	require.NoError(t, err, "прерванное удаление возобновляется")
	assert.Empty(t, del.FailureReason)
	assert.True(t, del.CompletedAt.IsZero())
	assert.Equal(t, []DeletionStep{steps[0], {Owner: "telemetry", Status: DeletionStepPending, Attempts: 25}}, del.Steps,
		"шаг с отказом снова ожидает, выполненный — выполнен")
	_, err = del.Apply(DataRequestUpdate{Status: DataRequestCompleted}, requested.Add(2*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, uuid.Nil, del.RequestedBy, "заявитель обезличен")
	changed, err = del.Apply(DataRequestUpdate{Status: DataRequestCompleted, Steps: nil}, requested.Add(3*time.Hour))
	require.NoError(t, err)
	assert.False(t, changed)

	exp := NewDataRequest(uuid.New(), uuid.New(), DataRequestExport, uuid.New(), requested)
	_, err = exp.Apply(DataRequestUpdate{Status: DataRequestFailed, Steps: steps}, requested)
	require.NoError(t, err)
	assert.Nil(t, exp.Steps, "у выгрузки шагов нет")
	_, err = exp.Apply(DataRequestUpdate{Status: DataRequestInProgress}, requested)
	require.ErrorIs(t, err, ErrDataRequestTransition, "прерванную выгрузку запрашивают заново")
}

// Ожидание удаления: статус, срок; пробному тарифу без окончания
// пробного периода оно проставляется; повтор — без изменений.
func TestTenant_ScheduleDeletion(t *testing.T) {
	t.Parallel()
	tn, err := NewRegisteredTenant(uuid.New(), "Школа", requested)
	require.NoError(t, err)
	at := requested.Add(30 * 24 * time.Hour)
	assert.True(t, tn.ScheduleDeletion(at, requested))
	assert.Equal(t, StatusPendingDeletion, tn.Status)
	assert.Equal(t, at, tn.DeletionScheduledAt)
	assert.Equal(t, requested, tn.TrialEndsAt)
	assert.False(t, tn.ScheduleDeletion(at.Add(time.Hour), requested))
	assert.Equal(t, at, tn.DeletionScheduledAt)

	// Заблокированная в восстановленной копии (повтор удаления, R1.5.4):
	// статус до блокировки и основание сбрасываются.
	blocked, err := NewRegisteredTenant(uuid.New(), "Гимназия", requested)
	require.NoError(t, err)
	_, err = blocked.Block("массовая рассылка")
	require.NoError(t, err)
	assert.True(t, blocked.ScheduleDeletion(at, requested))
	assert.Equal(t, StatusPendingDeletion, blocked.Status)
	assert.Empty(t, blocked.BlockedFrom)
	assert.Empty(t, blocked.StatusReason)
}

// R1.5.4: заявка на удаление после восстановления копии исполняется
// заново — шаги сначала, отказ снимается; исполненная заявка и выгрузка
// не меняются.
func TestDataRequest_Replay(t *testing.T) {
	t.Parallel()
	later := requested.Add(time.Hour)
	del := NewDataRequest(uuid.New(), uuid.New(), DataRequestDeletion, uuid.Nil, requested)
	_, err := del.Apply(DataRequestUpdate{Status: DataRequestFailed, FailureReason: "шаг identity",
		Steps: []DeletionStep{{Owner: "devices", Status: DeletionStepDone, Attempts: 1}}}, requested)
	require.NoError(t, err)
	assert.True(t, del.Replay(later))
	assert.Equal(t, DataRequestInProgress, del.Status)
	assert.Empty(t, del.Steps)
	assert.NotNil(t, del.Steps, "пустой перечень, а не NULL")
	assert.Empty(t, del.FailureReason)
	assert.True(t, del.CompletedAt.IsZero())
	assert.Equal(t, later, del.UpdatedAt)

	pending := NewDataRequest(uuid.New(), uuid.New(), DataRequestDeletion, uuid.Nil, requested)
	assert.True(t, pending.Replay(later))
	assert.Equal(t, DataRequestPending, pending.Status)

	_, err = del.Apply(DataRequestUpdate{Status: DataRequestCompleted}, later)
	require.NoError(t, err)
	assert.False(t, del.Replay(later), "исполненная — новая заявка")
	exp := NewDataRequest(uuid.New(), uuid.New(), DataRequestExport, uuid.New(), requested)
	assert.False(t, exp.Replay(later))
}
