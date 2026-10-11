//go:build integration

package objstore_test

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/objectstore"
	"alveola/internal/platform/testkit"
	"alveola/internal/scheduler/adapter/objstore"
	"alveola/internal/scheduler/app/datareq"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// Журнал уничтожений (R1.5.4): запись на организацию, повтор
// перезаписывает её; перечень — все записи; архивы выгрузки организации
// удаляются, не задевая журнал; объект чужого формата — отказ перечня.
func TestJournal_RecordList(t *testing.T) {
	t.Parallel()
	s := testkit.ObjectStore(t)
	b, err := objectstore.Open(s.Config(), s.Bucket)
	require.NoError(t, err)
	j := objstore.NewJournal(b)
	at := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	first := datareq.KeyDestruction{TenantID: uuid.New(), RequestID: uuid.New(), RequestedAt: at, RecordedAt: at.Add(time.Hour)}
	second := datareq.KeyDestruction{TenantID: uuid.New(), RequestID: uuid.New(), RequestedAt: at, RecordedAt: at.Add(2 * time.Hour)}
	require.NoError(t, j.Record(t.Context(), first))
	require.NoError(t, j.Record(t.Context(), second))
	first.RecordedAt = at.Add(3 * time.Hour)
	require.NoError(t, j.Record(t.Context(), first), "повтор шага перезаписывает запись")

	archives := objstore.New(b)
	_, err = archives.Put(t.Context(), datareq.TenantPrefix(first.TenantID)+"a.zip", bytes.NewReader([]byte("zip")))
	require.NoError(t, err)
	_, err = archives.RemovePrefix(t.Context(), datareq.TenantPrefix(first.TenantID))
	require.NoError(t, err)

	got, err := j.List(t.Context())
	require.NoError(t, err)
	byTenant := map[uuid.UUID]datareq.KeyDestruction{}
	for _, e := range got {
		byTenant[e.TenantID] = e
	}
	assert.True(t, byTenant[first.TenantID].RecordedAt.Equal(first.RecordedAt))
	assert.Equal(t, first.RequestID, byTenant[first.TenantID].RequestID)
	assert.Equal(t, second.RequestID, byTenant[second.TenantID].RequestID)

	require.NoError(t, b.Put(t.Context(), objstore.JournalPrefix+"broken.json", bytes.NewReader([]byte(`{"x":1}`)), 7,
		"application/json"))
	_, err = j.List(t.Context())
	require.ErrorContains(t, err, "неизвестный формат")
}
