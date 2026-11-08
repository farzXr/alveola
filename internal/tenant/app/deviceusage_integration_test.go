//go:build integration

package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/platform/msgbus"
	tenantbus "alveola/internal/tenant/adapter/bus"
	"alveola/internal/tenant/adapter/repo"
	"alveola/internal/tenant/app/deviceusage"
)

// Проекция устройств (R2.5.5): занятое устройствами и число устройств
// площадок — из событий device.binding.changed. Повтор и опоздавшее событие
// итог не меняют; переход в другую организацию снимает устройство у
// прежней; событие организации, которой нет, отбрасывается без строки.
func TestDeviceUsage_ProjectionFromEvents(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := register(t, e, uuid.New())
	b := register(t, e, uuid.New())
	p := deviceusage.New(e.pool, repo.DeviceUsageRepo{})
	sub := tenantbus.NewDevices(p)
	at := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	send := func(ev deviceport.DeviceBindingChanged) {
		t.Helper()
		require.NoError(t, sub.Handle(ctx, msgbus.Event{Topic: deviceport.TopicDeviceBindingChanged,
			Type: deviceport.EventTypeDeviceBindingChanged, Payload: mustJSON(t, ev)}))
	}
	ptr := func(id uuid.UUID) *uuid.UUID { return &id }
	site1, site2 := uuid.New(), uuid.New()
	d1, d2, d3 := uuid.New(), uuid.New(), uuid.New()

	bound1 := deviceport.DeviceBindingChanged{DeviceID: d1, ChangeKind: deviceport.BindingBound,
		CurrentTenantID: ptr(a.TenantID), BindingGeneration: 1, ChangedAt: msgbus.At(at)}
	send(bound1)
	send(bound1) // повтор доставки
	send(deviceport.DeviceBindingChanged{DeviceID: d1, ChangeKind: deviceport.BindingSiteAssigned,
		PreviousTenantID: ptr(a.TenantID), CurrentTenantID: ptr(a.TenantID), CurrentSiteID: ptr(site1),
		BindingGeneration: 1, ChangedAt: msgbus.At(at.Add(time.Minute))})
	send(bound1) // опоздавшая привязка не снимает площадку
	send(deviceport.DeviceBindingChanged{DeviceID: d2, ChangeKind: deviceport.BindingBound,
		CurrentTenantID: ptr(a.TenantID), CurrentSiteID: ptr(site1), BindingGeneration: 1, ChangedAt: msgbus.At(at)})
	// d3: A, затем переход в B с новым номером привязки; опоздавшая
	// привязка к A после перехода — старше и не возвращает устройство.
	bound3 := deviceport.DeviceBindingChanged{DeviceID: d3, ChangeKind: deviceport.BindingBound,
		CurrentTenantID: ptr(a.TenantID), CurrentSiteID: ptr(site2), BindingGeneration: 1, ChangedAt: msgbus.At(at)}
	send(bound3)
	send(deviceport.DeviceBindingChanged{DeviceID: d3, ChangeKind: deviceport.BindingForceRebound,
		PreviousTenantID: ptr(a.TenantID), CurrentTenantID: ptr(b.TenantID), PreviousSiteID: ptr(site2),
		BindingGeneration: 2, CertificateRevoked: true, ChangedAt: msgbus.At(at.Add(2 * time.Minute))})
	send(bound3)
	// d2 отвязан, событие отвязки пришло дважды.
	unbound2 := deviceport.DeviceBindingChanged{DeviceID: d2, ChangeKind: deviceport.BindingUnbound,
		PreviousTenantID: ptr(a.TenantID), PreviousSiteID: ptr(site1), BindingGeneration: 2,
		ChangedAt: msgbus.At(at.Add(3 * time.Minute))}
	send(unbound2)
	send(unbound2)
	send(deviceport.DeviceBindingChanged{DeviceID: uuid.New(), ChangeKind: deviceport.BindingBound,
		CurrentTenantID: ptr(uuid.New()), BindingGeneration: 1, ChangedAt: msgbus.At(at)}) // организации нет

	got, err := p.CountDevices(ctx, deviceport.CountDevicesRequest{TenantID: a.TenantID, SiteIDs: []uuid.UUID{site1, site2}})
	require.NoError(t, err)
	assert.Equal(t, deviceport.CountDevicesResponse{BoundCount: 1,
		SiteCounts: map[uuid.UUID]int32{site1: 1, site2: 0}}, got)
	gotB, err := p.CountDevices(ctx, deviceport.CountDevicesRequest{TenantID: b.TenantID})
	require.NoError(t, err)
	assert.Equal(t, deviceport.CountDevicesResponse{BoundCount: 1}, gotB)

	admin, err := pgx.Connect(ctx, e.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, admin.Close(context.Background())) }()
	var rows int
	require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM tenants.device_usage WHERE tenant_id = ANY($1)`,
		[]uuid.UUID{a.TenantID, b.TenantID}).Scan(&rows))
	assert.Equal(t, 4, rows, "строки организации, которой нет, не появилось")

	err = sub.Handle(ctx, msgbus.Event{Topic: deviceport.TopicDeviceBindingChanged,
		Payload: mustJSON(t, deviceport.DeviceBindingChanged{ChangeKind: deviceport.BindingBound})})
	var defect *msgbus.DefectError
	assert.ErrorAs(t, err, &defect, "событие без устройства — дефект сообщения")
}
