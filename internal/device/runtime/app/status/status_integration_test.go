//go:build integration

package status_test

import (
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/runtime/adapter/cache"
	"alveola/internal/device/runtime/app/status"
	"alveola/internal/device/runtime/domain"
	"alveola/internal/device/runtime/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// Состояние связи отфильтровано по организации (10h/09, tenantFilterRule):
// запрос с идентификатором устройства другой организации получает
// UNKNOWN, как устройство без записи, — не его состояние; своё
// устройство — ONLINE с последним признаком и площадкой; пакет — по
// элементу на каждое запрошенное устройство, в порядке запроса.
func TestStatus_TenantFilterAndUnknown(t *testing.T) {
	t.Parallel()
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	store := cache.New(rdb)
	svc := status.New(store)
	ctx := t.Context()
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	own := domain.DeviceRef{DeviceID: uuid.New(), TenantID: uuid.New(), SiteID: uuid.New()}
	require.NoError(t, store.Track(ctx, own))
	_, _, _, err := store.Heartbeat(ctx, own.DeviceID, at, domain.HeartbeatTimeout)
	require.NoError(t, err)

	got, err := svc.GetDeviceStatus(ctx, port.GetDeviceStatusRequest{TenantID: own.TenantID, DeviceID: own.DeviceID})
	require.NoError(t, err)
	assert.Equal(t, port.DeviceConnectivity{DeviceID: own.DeviceID, TenantID: own.TenantID, SiteID: own.SiteID,
		State: port.StateOnline, Reason: port.ReasonReconnect, LastSeenAt: at, ChangedAt: at, TimeoutSec: 85}, got.Connectivity)

	stranger := uuid.New()
	foreign, err := svc.GetDeviceStatus(ctx, port.GetDeviceStatusRequest{TenantID: stranger, DeviceID: own.DeviceID})
	require.NoError(t, err)
	assert.Equal(t, port.StateUnknown, foreign.Connectivity.State, "чужое состояние не раскрывается")
	assert.True(t, foreign.Connectivity.LastSeenAt.IsZero())
	assert.Equal(t, stranger, foreign.Connectivity.TenantID)

	missing := uuid.New()
	batch, err := svc.BatchGetDeviceStatus(ctx, port.BatchGetDeviceStatusRequest{TenantID: own.TenantID,
		DeviceIDs: []uuid.UUID{missing, own.DeviceID}})
	require.NoError(t, err)
	require.Len(t, batch.Items, 2)
	assert.Equal(t, missing, batch.Items[0].DeviceID)
	assert.Equal(t, port.StateUnknown, batch.Items[0].State, "нет записи — «нет сведений», не OFFLINE")
	assert.Equal(t, port.StateOnline, batch.Items[1].State)

	_, err = svc.GetDeviceStatus(ctx, port.GetDeviceStatusRequest{DeviceID: own.DeviceID})
	assert.True(t, apperr.Is(err, apperr.Invalid))
}
