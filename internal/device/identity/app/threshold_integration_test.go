//go:build integration

package app_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tenantport "alveola/internal/tenant/port"
)

// FR-12, R1.6.5: привязка, переведшая занятое устройств через порог 80 %
// предела, пишет usage.threshold.reached в devices.outbox в той же
// транзакции. Предел пробного тарифа в моке — 5: у организации A уже
// есть устройство фикстуры, привязки второго и третьего — 2 и 3 из 5,
// четвёртого — 4 из 5 (80 %): одно событие с ресурсом devices; пятое
// события не даёт.
func TestBind_WarningThresholdEvent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := range 4 {
		serial := fmt.Sprintf("ALV-165-%d", i)
		dev := importOne(t, e, serial)
		require.NoError(t, bindAs(t, e, e.tenants.A.ID, serial, string(dev.Code)))
	}
	rows, err := e.admin.Query(t.Context(),
		`SELECT payload FROM devices.outbox WHERE tenant_id = $1 AND topic = 'usage.threshold.reached.v1'`, e.tenants.A.ID)
	require.NoError(t, err)
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	require.Len(t, payloads, 1, "одно пересечение порога")
	var ev tenantport.UsageThresholdReached
	require.NoError(t, json.Unmarshal(payloads[0], &ev))
	assert.Equal(t, tenantport.UsageThresholdReached{TenantID: e.tenants.A.ID, Resource: tenantport.UsageResourceDevices,
		Current: 4, Limit: 5, ReachedAt: ev.ReachedAt}, ev)
}
