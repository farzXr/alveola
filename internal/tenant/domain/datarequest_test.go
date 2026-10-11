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
