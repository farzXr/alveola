//go:build integration

package app_test

import (
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/adapter/repo"
	"alveola/internal/device/identity/app"
	"alveola/internal/device/identity/app/batch"
	"alveola/internal/device/identity/app/binding"
	"alveola/internal/device/identity/app/claim"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/ratelimit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// attempt — попытка привязки от пользователя user с адреса addr.
func attempt(t *testing.T, e *env, tenant, user uuid.UUID, addr, serial, code string) error {
	t.Helper()
	req := port.BindDeviceRequest{TenantID: tenant, SerialNumber: serial, ClaimCode: code, RequestedBy: user}
	if addr != "" {
		req.ClientAddress = netip.MustParseAddr(addr)
	}
	_, err := e.devices.BindDevice(t.Context(), req)
	return err
}

// wrongCode — допустимый по формату код, заведомо отличный от code.
func wrongCode(code batch.Result) string {
	if code.Code[0] == '0' {
		return "1" + string(code.Code[1:])
	}
	return "0" + string(code.Code[1:])
}

// claimState — счётчик попыток устройства в devices.device_claims.
func claimState(t *testing.T, e *env, device uuid.UUID) (int, bool) {
	t.Helper()
	var (
		failed int
		locked bool
	)
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT failed_attempts, locked_until IS NOT NULL FROM devices.device_claims WHERE device_id = $1`, device).
		Scan(&failed, &locked))
	return failed, locked
}

// TC-FR14a-01 и TC-FR14a-02 (US-305): пять неверных кодов подряд —
// шестая попытка отклоняется даже с верным кодом, ответом
// несуществующего устройства (404, то же время). Счётчик сохраняется,
// хотя каждая неудачная привязка откатывается: после каждой попытки
// failed_attempts в базе на единицу больше, после пятой — блокировка.
//
// Мутация «перенести счёт попытки в транзакцию привязки» (10f/07,
// reserveBeforeCheckRule) этот тест роняет: откат неудачной привязки
// откатил бы и счёт, и шестая попытка с верным кодом привязала бы
// устройство.
func TestBind_TC_FR14a_01_02_SixthAttemptRejected(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	dev := importOne(t, e, "ALV-305-1")
	user := uuid.New()
	for i := 1; i <= claim.MaxAttempts; i++ {
		err := attempt(t, e, e.tenants.A.ID, user, "", "ALV-305-1", wrongCode(dev))
		require.True(t, apperr.Is(err, apperr.NotFound), "попытка %d: %v", i, err)
		failed, locked := claimState(t, e, dev.DeviceID)
		assert.Equal(t, i, failed, "TC-FR14a-02: счётчик сохранён несмотря на отказ операции (попытка %d)", i)
		assert.Equal(t, i == claim.MaxAttempts, locked, "блокировка — после пятой")
	}

	err := attempt(t, e, e.tenants.A.ID, user, "", "ALV-305-1", string(dev.Code))
	require.Error(t, err, "TC-FR14a-01: шестая попытка отклонена и с верным кодом")
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
	assert.Empty(t, apperr.DetailOf(err))
	assert.Contains(t, err.Error(), "серийным номером и кодом привязки не найдено", "тот же отказ, что у несуществующего устройства")
	assert.Len(t, e.waits.all(), claim.MaxAttempts+1, "и тот же минимум длительности")

	var status string
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT status FROM devices.devices WHERE device_id = $1`, dev.DeviceID).Scan(&status))
	assert.Equal(t, "PROVISIONED", status)
}

// TC-FR14a-03: блокировка снимается по истечении времени, без
// вмешательства поддержки: через 15 минут верный код привязывает
// устройство, а счёт неудач обнуляется.
func TestBind_TC_FR14a_03_LockExpires(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	dev := importOne(t, e, "ALV-305-3")
	user := uuid.New()
	for range claim.MaxAttempts {
		require.Error(t, attempt(t, e, e.tenants.A.ID, user, "", "ALV-305-3", wrongCode(dev)))
	}
	e.clock.Advance(claim.LockDuration - time.Second)
	assert.True(t, apperr.Is(attempt(t, e, e.tenants.A.ID, user, "", "ALV-305-3", string(dev.Code)), apperr.NotFound),
		"за секунду до конца блокировки — ещё отказ")

	e.clock.Advance(time.Second)
	require.NoError(t, attempt(t, e, e.tenants.A.ID, user, "", "ALV-305-3", string(dev.Code)), "блокировка снята по времени")
	failed, locked := claimState(t, e, dev.DeviceID)
	assert.Zero(t, failed)
	assert.False(t, locked)
}

// TC-FR14a-04: измерений четыре, сработавшего одного достаточно.
// «Веерный» перебор — один код ко многим устройствам: счётчик каждого
// устройства не выше единицы, но пятая неудача пользователя
// (организации) блокирует и шестое устройство с верным кодом.
func TestBind_TC_FR14a_04_FanOut(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	items := make([]batch.Item, 0, 6)
	for i := range 6 {
		items = append(items, batch.Item{Line: i + 2, Serial: fmt.Sprintf("ALV-FAN-%d", i)})
	}
	devs, err := e.batch.Import(t.Context(), items)
	require.NoError(t, err)

	fan := uuid.New()
	for _, d := range devs[:claim.MaxAttempts] {
		require.True(t, apperr.Is(attempt(t, e, e.tenants.A.ID, fan, "", d.Serial, wrongCode(devs[5])), apperr.NotFound))
		failed, _ := claimState(t, e, d.DeviceID)
		assert.Equal(t, 1, failed, "счётчик устройства при веерном переборе — единица")
	}
	err = attempt(t, e, e.tenants.A.ID, fan, "", devs[5].Serial, string(devs[5].Code))
	assert.True(t, apperr.Is(err, apperr.NotFound), "веерный перебор отсечён по пользователю и организации: %v", err)

}

// TC-FR14a-04, измерение «адрес»: оно действует поперёк организаций и
// пользователей — две неудачи в tenant-A и три в tenant-B с одного адреса
// (у каждой организации и каждого пользователя — меньше пяти) блокируют
// попытку третьего пользователя с того же адреса, а с другого адреса та
// же попытка проходит.
func TestBind_TC_FR14a_04_AddressDimension(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	dev := importOne(t, e, "ALV-ADDR-1")
	u1, u2, u3 := uuid.New(), uuid.New(), uuid.New()
	for i := range claim.MaxAttempts {
		tenant, user := e.tenants.A.ID, u1
		if i >= 2 {
			tenant, user = e.tenants.B.ID, u2
		}
		require.Error(t, attempt(t, e, tenant, user, "198.51.100.7", "ALV-NONE-"+fmt.Sprint(i), string(dev.Code)))
	}
	err := attempt(t, e, e.tenants.B.ID, u3, "198.51.100.7", dev.Serial, string(dev.Code))
	assert.True(t, apperr.Is(err, apperr.NotFound), "пятая неудача с адреса блокирует адрес: %v", err)
	require.NoError(t, attempt(t, e, e.tenants.B.ID, u3, "198.51.100.8", dev.Serial, string(dev.Code)),
		"с другого адреса — привязка")
}

// «Не более 5 неудач ПОДРЯД»: верный код обнуляет счёт пользователя и
// организации — четыре неудачи, успех, ещё четыре неудачи и успех.
func TestBind_SuccessResetsCounters(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	devs, err := e.batch.Import(t.Context(), []batch.Item{{Line: 2, Serial: "ALV-R-1"}, {Line: 3, Serial: "ALV-R-2"}})
	require.NoError(t, err)
	user := uuid.New()
	for _, d := range devs {
		for range claim.MaxAttempts - 1 {
			require.Error(t, attempt(t, e, e.tenants.A.ID, user, "192.0.2.1", "ALV-NONE", string(d.Code)))
		}
		require.NoError(t, attempt(t, e, e.tenants.A.ID, user, "192.0.2.1", d.Serial, string(d.Code)))
	}
	keys, err := e.rdb.Keys(t.Context(), "ratelimit:claim:*").Result()
	require.NoError(t, err)
	assert.Empty(t, keys, "счётчики измерений сброшены")
}

// Счётчики Redis недоступны — попытки проверяются без них (13a,
// раздел 11.5: «fail-open»), а измерение «устройство» в PostgreSQL
// продолжает блокировать перебор.
func TestBind_RedisDownFallsBackToDeviceCounter(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	dead := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { assert.NoError(t, dead.Close()) })
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetTenant(t.Context(), tenantport.GetTenantRequest{TenantID: e.tenants.A.ID}).
		Return(tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{TenantID: e.tenants.A.ID, Status: tenantport.StatusTrial}}, nil)
	tenants.EXPECT().GetPlanLimits(t.Context(), tenantport.GetPlanLimitsRequest{TenantID: e.tenants.A.ID}).
		Return(tenantport.GetPlanLimitsResponse{DeviceLimit: 5, HistoryRetentionDays: 14}, nil)
	events, err := inproc.OutboxPublisher(outbox.Table("devices"), e.clock)
	require.NoError(t, err)
	r := repo.NewDeviceRepo()
	attempts := claim.New(e.pool, r, ratelimit.New(dead, e.clock), e.clock, nil)
	relations, err := relation.NewWriter(outbox.Table("devices"), e.clock)
	require.NoError(t, err)
	devices := app.New(e.pool, r, binding.New(e.pool, r, tenants, events, relations, e.mac, attempts, e.clock,
		binding.WithFailureFloor(0, e.waits.wait)))

	dev := importOne(t, e, "ALV-DOWN-1")
	for range claim.MaxAttempts {
		_, err := devices.BindDevice(t.Context(), port.BindDeviceRequest{TenantID: e.tenants.A.ID, SerialNumber: "ALV-DOWN-1",
			ClaimCode: wrongCode(dev), RequestedBy: uuid.New()})
		require.True(t, apperr.Is(err, apperr.NotFound), "%v", err)
	}
	_, err = devices.BindDevice(t.Context(), port.BindDeviceRequest{TenantID: e.tenants.A.ID, SerialNumber: "ALV-DOWN-1",
		ClaimCode: string(dev.Code), RequestedBy: uuid.New()})
	assert.True(t, apperr.Is(err, apperr.NotFound), "счётчик устройства блокирует и без Redis: %v", err)
}
