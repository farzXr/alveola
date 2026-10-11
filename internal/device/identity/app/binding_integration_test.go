//go:build integration

package app_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/app/batch"
	"alveola/internal/device/identity/app/binding"
	"alveola/internal/device/identity/app/registry"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	tenantport "alveola/internal/tenant/port"
)

// importOne заносит устройство партии и возвращает его с кодом.
func importOne(t *testing.T, e *env, serial string) batch.Result {
	t.Helper()
	res, err := e.batch.Import(t.Context(), []batch.Item{{Line: 2, Serial: serial}})
	require.NoError(t, err)
	return res[0]
}

// US-302: устройство партии привязывается по серийному номеру и коду с
// корпуса (регистр и дефис не важны). Строка получает организацию, копию
// её статуса и срок хранения по тарифу (И-4, Р-7), номер привязки 1;
// код погашен; в той же транзакции — device.binding.changed (BOUND);
// конвейер приёма разрешает устройство; карточку видит своя организация,
// чужая — 404.
func TestUS302_BindDevice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	dev := importOne(t, e, "ALV-302-1")

	resp, err := e.devices.BindDevice(ctx, port.BindDeviceRequest{
		TenantID: e.tenants.A.ID, SerialNumber: " ALV-302-1 ", ClaimCode: strings.ToLower(dev.Code.Display()),
		Room: " Кабинет 312 ",
	})
	require.NoError(t, err)
	got := resp.Device
	assert.Equal(t, dev.DeviceID, got.DeviceID)
	assert.Equal(t, e.tenants.A.ID, got.TenantID)
	assert.Equal(t, port.DeviceStatusBound, got.Status)
	assert.Equal(t, int64(1), got.BindingGeneration)
	assert.Equal(t, "Кабинет 312", got.Room)
	assert.Equal(t, uuid.Nil, got.SiteID, "после привязки устройство нераспределено (FR-54)")
	assert.Equal(t, now, got.BoundAt)
	assert.Empty(t, e.waits.all(), "успех не ждёт нижней границы отказа")

	var (
		tenantStatus string
		retention    int32
		hmac         []byte
	)
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT d.tenant_status, d.retention_days, c.claim_code_hmac
		FROM devices.devices d JOIN devices.device_claims c USING (device_id) WHERE d.device_id = $1`, dev.DeviceID).
		Scan(&tenantStatus, &retention, &hmac))
	assert.Equal(t, "TRIAL", tenantStatus, "статус организации денормализован (И-4)")
	assert.Equal(t, int32(14), retention, "срок хранения по тарифу (Р-7)")
	assert.Nil(t, hmac, "код одноразовый: погашен привязкой (FR-14b)")

	var (
		key     string
		payload []byte
	)
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT relation_key, payload FROM devices.outbox WHERE topic = 'device.binding.changed.v1'`).Scan(&key, &payload))
	assert.Equal(t, dev.DeviceID.String(), key)
	var body map[string]any
	require.NoError(t, json.Unmarshal(payload, &body))
	assert.Equal(t, "BOUND", body["change_kind"])
	assert.Equal(t, e.tenants.A.ID.String(), body["current_tenant_id"])
	assert.Nil(t, body["previous_tenant_id"])
	assert.Equal(t, float64(1), body["binding_generation"])

	r, err := e.devices.ResolveDevice(ctx, port.ResolveDeviceRequest{DeviceID: dev.DeviceID})
	require.NoError(t, err)
	assert.True(t, r.Valid, "показания привязанного устройства принимаются")
	assert.Equal(t, e.tenants.A.ID, r.TenantID)

	card, err := e.devices.GetDevice(ctx, port.GetDeviceRequest{TenantID: e.tenants.A.ID, DeviceID: dev.DeviceID})
	require.NoError(t, err)
	assert.Equal(t, got, card.Device)
	_, err = e.devices.GetDevice(ctx, port.GetDeviceRequest{TenantID: e.tenants.B.ID, DeviceID: dev.DeviceID})
	assert.True(t, apperr.Is(err, apperr.NotFound), "чужая организация устройства не видит (FR-51)")
}

// TC-FR14-01 и US-302 «неверный код неотличим от несуществующего
// устройства»: неверный код, несуществующий серийный номер, устройство
// чужой организации, уже погашенный код и (с R0.5.3) заблокированные
// попытки дают одну и ту же ошибку — тот же вид, ни пояснения, ни поля, —
// и каждый отказ ждёт до одной нижней границы длительности. Устройство с
// неверным кодом остаётся непривязанным.
func TestBind_TC_FR14_01_RejectionsIndistinguishable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	dev := importOne(t, e, "ALV-14-1")
	other := importOne(t, e, "ALV-14-2")
	bind := func(serial, code string) error {
		_, err := e.devices.BindDevice(ctx, port.BindDeviceRequest{TenantID: e.tenants.A.ID, SerialNumber: serial, ClaimCode: code})
		return err
	}
	// Успешная привязка — первой: с R0.5.3 после пяти неудач подряд
	// попытки организации блокируются, и отказы сверх пяти дают тот же
	// 404 уже по блокировке.
	require.NoError(t, bind("ALV-14-2", string(other.Code)))
	cases := map[string]error{
		"неверный код":                       bind("ALV-14-1", string(other.Code)),
		"несуществующий серийный номер":      bind("ALV-14-NONE", string(dev.Code)),
		"устройство другой организации":      bind("tenant-B-device-1", string(dev.Code)),
		"устройство своей организации":       bind("tenant-A-device-1", string(dev.Code)),
		"погашенный код":                     bind("ALV-14-2", string(other.Code)),
		"код верен, но серийный номер чужой": bind("tenant-B-device-1", string(other.Code)),
		"попытки заблокированы (R0.5.3)":     bind("ALV-14-1", string(dev.Code)),
	}

	for name, err := range cases {
		require.Error(t, err, name)
		assert.Equal(t, apperr.NotFound, apperr.KindOf(err), name)
		assert.Empty(t, apperr.DetailOf(err), "%s: пояснения у 404 нет", name)
		assert.Empty(t, apperr.ViolationsOf(err), name)
		assert.Contains(t, err.Error(), "серийным номером и кодом привязки не найдено", name)
	}
	waits := e.waits.all()
	require.Len(t, waits, len(cases), "каждый отказ ждёт нижней границы")
	for _, w := range waits {
		assert.Equal(t, binding.FailureFloor, w, "часы теста стоят: ожидание — вся граница")
	}

	var status string
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT status FROM devices.devices WHERE device_id = $1`, dev.DeviceID).Scan(&status))
	assert.Equal(t, "PROVISIONED", status, "неверный код устройство не привязывает")
}

// TC-FR15-01: предел устройств проверяется при привязке. У организации
// пробного тарифа (5 устройств) уже 5 — привязка шестого отклоняется 429
// quota-exceeded с пределом, а не 409; устройство остаётся непривязанным,
// его код — действующим.
func TestBind_TC_FR15_01_DeviceLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	for i := range 4 {
		_, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: e.tenants.A.ID, Serial: fmt.Sprintf("ALV-15-R%d", i)})
		require.NoError(t, err)
	}
	dev := importOne(t, e, "ALV-15-1")
	_, err := e.devices.BindDevice(ctx, port.BindDeviceRequest{TenantID: e.tenants.A.ID, SerialNumber: "ALV-15-1", ClaimCode: string(dev.Code)})
	require.Error(t, err)
	assert.True(t, apperr.Is(err, apperr.QuotaExceeded), "%v", err)
	q, ok := apperr.QuotaOf(err)
	require.True(t, ok)
	assert.Equal(t, apperr.Quota{Resource: "devices", Current: 5, Limit: 5}, q)
	assert.Contains(t, apperr.DetailOf(err), "занято 5 из 5")

	var hmac []byte
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT claim_code_hmac FROM devices.device_claims WHERE device_id = $1`, dev.DeviceID).Scan(&hmac))
	assert.NotNil(t, hmac, "код не погашен отказом")
	_, err = e.devices.BindDevice(ctx, port.BindDeviceRequest{TenantID: e.tenants.B.ID, SerialNumber: "ALV-15-1", ClaimCode: string(dev.Code)})
	require.NoError(t, err, "у другой организации свой предел")
}

// Квота резервируется в транзакции привязки (device_identity.proto,
// BindDevice): пять одновременных привязок в организацию с четырьмя
// свободными местами — ровно четыре успеха. Пять, а не больше: попыток
// организации — не больше пяти подряд (R0.5.3).
func TestBind_ConcurrentQuota(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	items := make([]batch.Item, 5)
	for i := range items {
		items[i] = batch.Item{Line: i + 2, Serial: fmt.Sprintf("ALV-CQ-%d", i)}
	}
	devs, err := e.batch.Import(ctx, items)
	require.NoError(t, err)

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		ok    int
		quota int
	)
	for _, d := range devs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.devices.BindDevice(ctx, port.BindDeviceRequest{TenantID: e.tenants.A.ID, SerialNumber: d.Serial, ClaimCode: string(d.Code)})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case apperr.Is(err, apperr.QuotaExceeded):
				quota++
			default:
				t.Errorf("привязка %s: %v", d.Serial, err)
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, 4, ok, "свободных мест четыре (одно занято устройством фикстуры)")
	assert.Equal(t, 1, quota)
}

// Организация, не принимающая устройств, — 409 с пояснением, что
// сделать; попытка подбора при этом не выполняется.
func TestBind_TenantNotOperational(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	dev := importOne(t, e, "ALV-NO-1")
	for status, detail := range map[tenantport.Status]string{
		tenantport.StatusPendingVerification: "Подтвердите адрес электронной почты владельца",
		tenantport.StatusPendingPayment:      "Пробный период завершён",
	} {
		e.statuses.Store(e.tenants.A.ID, status)
		_, err := e.devices.BindDevice(ctx, port.BindDeviceRequest{TenantID: e.tenants.A.ID, SerialNumber: "ALV-NO-1", ClaimCode: string(dev.Code)})
		assert.True(t, apperr.Is(err, apperr.Conflict), "%s: %v", status, err)
		assert.Contains(t, apperr.DetailOf(err), detail, status)
	}
	assert.Empty(t, e.waits.all(), "отказ по состоянию организации — не отказ кода")
}

// Отказ по формату — 422 с полем: формат кода публичен и об устройстве
// ничего не говорит. Площадок до R1.3.5 нет — заданная площадка не
// найдена.
func TestBind_Validation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	for pointer, req := range map[string]port.BindDeviceRequest{
		"/serialNumber": {SerialNumber: "  ", ClaimCode: "ABCDE-FGHJK"},
		"/claimCode":    {SerialNumber: "ALV-V-1", ClaimCode: "123456"},
		"/room":         {SerialNumber: "ALV-V-1", ClaimCode: "ABCDE-FGHJK", Room: strings.Repeat("к", 101)},
		"/siteId":       {SerialNumber: "ALV-V-1", ClaimCode: "ABCDE-FGHJK", SiteID: uuid.New()},
	} {
		req.TenantID = e.tenants.A.ID
		_, err := e.devices.BindDevice(ctx, req)
		require.True(t, apperr.Is(err, apperr.Invalid), "%s: %v", pointer, err)
		assert.Equal(t, pointer, apperr.ViolationsOf(err)[0].Pointer)
	}
	_, err := e.devices.BindDevice(ctx, port.BindDeviceRequest{SerialNumber: "x", ClaimCode: "ABCDE-FGHJK"})
	assert.True(t, apperr.Is(err, apperr.Invalid), "без организации")
}

// ListDevices: устройства своей организации постранично в порядке
// идентификаторов; фильтр площадок — устройства площадки и, по признаку,
// нераспределённые.
func TestListDevices(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	for i := range 4 {
		_, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: e.tenants.A.ID, Serial: fmt.Sprintf("ALV-L-%d", i)})
		require.NoError(t, err)
	}
	site := uuid.New()
	_, err := e.admin.Exec(ctx, `UPDATE devices.devices SET site_id = $1 WHERE serial_number = 'ALV-L-0'`, site)
	require.NoError(t, err)

	var all []port.Device
	cursor := ""
	for range 5 {
		page, err := e.devices.ListDevices(ctx, port.ListDevicesRequest{TenantID: e.tenants.A.ID,
			Page: port.PageRequest{Cursor: cursor, Limit: 2}})
		require.NoError(t, err)
		all = append(all, page.Devices...)
		if cursor = page.Page.NextCursor; cursor == "" {
			break
		}
	}
	require.Len(t, all, 5, "четыре зарегистрированных и устройство фикстуры")
	for i := 1; i < len(all); i++ {
		assert.Less(t, all[i-1].DeviceID.String(), all[i].DeviceID.String(), "порядок идентификаторов")
		assert.Equal(t, e.tenants.A.ID, all[i].TenantID)
	}

	bySite, err := e.devices.ListDevices(ctx, port.ListDevicesRequest{TenantID: e.tenants.A.ID,
		SiteFilter: port.SiteFilter{SiteIDs: []uuid.UUID{site}}})
	require.NoError(t, err)
	require.Len(t, bySite.Devices, 1)
	assert.Equal(t, site, bySite.Devices[0].SiteID)
	withUnassigned, err := e.devices.ListDevices(ctx, port.ListDevicesRequest{TenantID: e.tenants.A.ID,
		SiteFilter: port.SiteFilter{SiteIDs: []uuid.UUID{site}, IncludeUnassigned: true}})
	require.NoError(t, err)
	assert.Len(t, withUnassigned.Devices, 5)

	garbage, err := e.devices.ListDevices(ctx, port.ListDevicesRequest{TenantID: e.tenants.A.ID, Page: port.PageRequest{Cursor: "%%%"}})
	require.NoError(t, err)
	assert.Empty(t, garbage.Devices, "нераспознанный курсор — пустая последняя страница")
}
