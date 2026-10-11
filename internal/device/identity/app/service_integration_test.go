//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/adapter/repo"
	"alveola/internal/device/identity/app"
	"alveola/internal/device/identity/app/batch"
	"alveola/internal/device/identity/app/binding"
	"alveola/internal/device/identity/app/claim"
	"alveola/internal/device/identity/app/diagnostics"
	"alveola/internal/device/identity/app/registry"
	"alveola/internal/device/identity/app/tenantstatus"
	"alveola/internal/device/identity/domain"
	"alveola/internal/device/identity/port"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

var now = time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)

type env struct {
	db       testkit.PostgresDB
	tenants  testkit.Tenants
	pool     *pg.Pool
	admin    *pgx.Conn
	registry *registry.Service
	devices  port.DeviceRegistry
	status   *tenantstatus.Service
	// mac, batch — имитовставка кодов привязки и загрузка партии (R0.5.1).
	mac   *crypto.MAC
	batch *batch.Service
	// clock — часы модуля; waits — ожидания нижней границы отказа
	// привязки (R0.5.2): записываются, а не выполняются.
	clock *clock.Fake
	waits *waitLog
	// statuses — статус организации в моке порта tenant (по умолчанию —
	// пробный период).
	statuses *sync.Map
	// rdb — Redis счётчиков попыток привязки (R0.5.3).
	rdb redis.UniversalClient
	// binding — привязка и отвязка напрямую: перевыпуск кода
	// (ResetClaimCode, R0.5.4) — служебная операция без метода порта.
	binding *binding.Manager
	// sites — площадки в моке порта tenant: площадка → организация
	// (GetSite, R1.3.5); нет в карте — apperr.NotFound.
	sites *sync.Map
	// certs — сертификаты устройств в фейке порта Device Provisioning, dlq
	// — очередь неразобранных (поиск по серийному номеру, R1.4.4).
	certs *fakeCerts
	dlq   *msgbus.FailedMessages
}

// fakeCerts — состояние сертификата устройства (порт Device
// Provisioning): устройство → ответ; нет — apperr.NotFound.
type fakeCerts struct{ m sync.Map }

func (f *fakeCerts) GetCertificateStatus(_ context.Context, req provisioningport.GetCertificateStatusRequest) (provisioningport.GetCertificateStatusResponse, error) {
	if v, ok := f.m.Load(req.DeviceID); ok {
		return v.(provisioningport.GetCertificateStatusResponse), nil //nolint:errcheck // в карту кладёт только тест
	}
	return provisioningport.GetCertificateStatusResponse{}, apperr.Wrap(apperr.NotFound, errors.New("сертификата нет"))
}

// waitLog — ожидания, которые привязка выполнила бы при отказе.
type waitLog struct {
	mu sync.Mutex
	d  []time.Duration
}

func (w *waitLog) wait(_ context.Context, d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.d = append(w.d, d)
}

func (w *waitLog) all() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]time.Duration(nil), w.d...)
}

// newEnv — база с фикстурой двух организаций; модуль tenant заменён
// моком порта (обе организации — на пробном периоде: срок хранения 14
// дней, не больше 5 устройств): модуль device/identity видит организации
// только через порт.
func newEnv(t *testing.T) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	tenants := testkit.TwoTenants(t, db)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })

	tenantPort := tenantmocks.NewTenant(t)
	statuses := &sync.Map{}
	tenantPort.EXPECT().GetTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error) {
			status := tenantport.StatusTrial
			if v, ok := statuses.Load(req.TenantID); ok {
				status = v.(tenantport.Status) //nolint:errcheck // в карту кладёт только тест
			}
			return tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{
				TenantID: req.TenantID, Status: status,
			}}, nil
		}).Maybe()
	sites := &sync.Map{}
	tenantPort.EXPECT().GetSite(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetSiteRequest) (tenantport.GetSiteResponse, error) {
			if owner, ok := sites.Load(req.SiteID); ok && owner == req.TenantID {
				return tenantport.GetSiteResponse{Site: tenantport.SiteInfo{SiteID: req.SiteID, TenantID: req.TenantID}}, nil
			}
			return tenantport.GetSiteResponse{}, apperr.Wrap(apperr.NotFound, errors.New("площадки нет"))
		}).Maybe()
	tenantPort.EXPECT().GetPlanLimits(mock.Anything, mock.Anything).
		Return(tenantport.GetPlanLimitsResponse{Plan: tenantport.PlanTrial, DeviceLimit: 5, HistoryRetentionDays: 14}, nil).Maybe()

	clk := clock.NewFake(now)
	events, err := inproc.OutboxPublisher(outbox.Table("devices"), clk)
	require.NoError(t, err)
	r := repo.NewDeviceRepo()
	mac, err := crypto.NewMAC([]byte("test-hmac-key-0123456789abcdef-32"))
	require.NoError(t, err)
	waits := &waitLog{}
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	attempts := claim.New(pool, r, ratelimit.New(rdb, clk), clk, nil)
	// Отношения движка авторизации — в ту же таблицу (R1.3.2).
	relations, err := relation.NewWriter(outbox.Table("devices"), clk)
	require.NoError(t, err)
	binder := binding.New(pool, r, tenantPort, events, relations, mac, attempts, clk,
		binding.WithFailureFloor(binding.FailureFloor, waits.wait))
	cipher, err := crypto.New(testkit.TestMasterKey)
	require.NoError(t, err)
	dlq, err := msgbus.NewFailedMessages(pool, cipher, clk, nil)
	require.NoError(t, err)
	certs := &fakeCerts{}
	return &env{
		db: db, tenants: tenants, pool: pool, admin: admin,
		registry: registry.New(pool, r, tenantPort, events, relations, clk),
		devices:  app.New(pool, r, binder, app.WithDiagnostics(diagnostics.New(pool, r, certs, dlq, tenantPort, clk))),
		certs:    certs,
		dlq:      dlq,
		status:   tenantstatus.New(pool, r),
		mac:      mac,
		batch:    batch.New(pool, r, mac, clk),
		clock:    clk,
		waits:    waits,
		statuses: statuses,
		rdb:      rdb,
		binding:  binder,
		sites:    sites,
	}
}

// Результат задачи R0.3.2: устройство, занесённое служебной регистрацией,
// разрешается в свою организацию портом, который вызывает конвейер
// приёма.
func TestRegisterAndResolve(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tenantA := e.tenants.A.ID

	d, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: tenantA, Serial: "SN-A-0001"})
	require.NoError(t, err)
	assert.Equal(t, byte(7), byte(d.ID.Version()))
	assert.Equal(t, domain.StatusBound, d.Status)
	assert.Equal(t, int32(14), d.RetentionDays, "срок хранения — из тарифа организации (Р-7)")
	assert.Equal(t, domain.TenantStatusTrial, d.TenantStatus, "статус организации денормализован (И-4)")

	r, err := e.devices.ResolveDevice(ctx, port.ResolveDeviceRequest{DeviceID: d.ID})
	require.NoError(t, err)
	assert.Equal(t, port.ResolveDeviceResponse{
		Valid: true, TenantID: tenantA, RetentionDays: 14, BindingGeneration: 1, CacheTTLSeconds: 60,
	}, r)

	// Неизвестное устройство — отказ, а не ошибка.
	r, err = e.devices.ResolveDevice(ctx, port.ResolveDeviceRequest{DeviceID: uuid.New()})
	require.NoError(t, err)
	assert.False(t, r.Valid)
	assert.Equal(t, port.FailureDeviceUnknown, r.Failure)

	_, err = e.devices.ResolveDevice(ctx, port.ResolveDeviceRequest{})
	assert.True(t, apperr.Is(err, apperr.Invalid))
}

// Регистрация в той же транзакции записывает device.binding.changed
// (BOUND) в devices.outbox: событие с организацией, ключом device_id и
// телом по схеме DeviceBindingChanged.avsc.
func TestRegister_PublishesBindingChanged(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tenantB := e.tenants.B.ID
	deviceID := uuid.New()

	_, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: tenantB, Serial: "SN-B-1", DeviceID: deviceID})
	require.NoError(t, err)

	var (
		tenant                *uuid.UUID
		key, topic, eventType string
		payload               []byte
	)
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT tenant_id, relation_key, topic, event_type, payload FROM devices.outbox WHERE kind = 'DOMAIN_EVENT'`).
		Scan(&tenant, &key, &topic, &eventType, &payload))
	require.NotNil(t, tenant)
	assert.Equal(t, tenantB, *tenant)
	assert.Equal(t, deviceID.String(), key, "ключ device.binding.changed — device_id (06, раздел 3)")
	assert.Equal(t, "device.binding.changed.v1", topic)
	assert.Equal(t, "alveola.device.v1.DeviceBindingChanged", eventType)

	var body map[string]any
	require.NoError(t, json.Unmarshal(payload, &body))
	assert.Equal(t, map[string]any{
		"device_id":           deviceID.String(),
		"change_kind":         "BOUND",
		"previous_tenant_id":  nil,
		"current_tenant_id":   tenantB.String(),
		"previous_site_id":    nil,
		"current_site_id":     nil,
		"binding_generation":  float64(1),
		"certificate_revoked": false,
		"changed_at":          float64(now.UnixMilli()),
	}, body)

	// Отношение организации устройства — в той же транзакции (R1.3.2).
	var op string
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT op, payload FROM devices.outbox WHERE kind = 'RELATION' AND relation_key = $1`,
		relation.DeviceOrganizationKey(deviceID)).Scan(&op, &payload))
	assert.Equal(t, "WRITE", op)
	assert.JSONEq(t, `{"delete":{"entity_type":"device","entity_ids":["`+deviceID.String()+`"],"relation":"organization"},
		"write":{"entity":{"type":"device","id":"`+deviceID.String()+`"},"relation":"organization",
		"subject":{"type":"organization","id":"`+tenantB.String()+`"}}}`, string(payload))
}

func TestRegister_DuplicateSerialIsConflict(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	_, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: e.tenants.A.ID, Serial: "SN-DUP"})
	require.NoError(t, err)
	// Серийный номер уникален поперёк организаций.
	_, err = e.registry.Register(ctx, registry.RegisterRequest{TenantID: e.tenants.B.ID, Serial: "SN-DUP"})
	require.ErrorIs(t, err, domain.ErrDuplicateSerial)
	assert.True(t, apperr.Is(err, apperr.Conflict))
}

// Отказы разрешения по состоянию устройства и организации — по строке
// devices.devices (статус организации — денормализованная колонка, И-4).
func TestResolve_Failures(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	register := func(serial string) uuid.UUID {
		d, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: e.tenants.A.ID, Serial: serial})
		require.NoError(t, err)
		return d.ID
	}
	suspended, blockedTenant, blockedDevice := register("SN-1"), register("SN-2"), register("SN-3")
	for _, q := range []struct {
		sql string
		id  uuid.UUID
	}{
		{`UPDATE devices.devices SET tenant_status = 'SUSPENDED_NONPAYMENT' WHERE device_id = $1`, suspended},
		{`UPDATE devices.devices SET tenant_status = 'BLOCKED_ADMIN' WHERE device_id = $1`, blockedTenant},
		{`UPDATE devices.devices SET status = 'BLOCKED', tenant_id = NULL, tenant_status = NULL WHERE device_id = $1`, blockedDevice},
	} {
		_, err := e.admin.Exec(ctx, q.sql, q.id)
		require.NoError(t, err)
	}
	unbound := uuid.New()
	_, err := e.admin.Exec(ctx, `
		INSERT INTO devices.devices (device_id, serial_number, status) VALUES ($1, 'SN-4', 'PROVISIONED')`, unbound)
	require.NoError(t, err)

	for id, want := range map[uuid.UUID]port.FailureClass{
		suspended:     port.FailureTenantSuspended,
		blockedTenant: port.FailureTenantBlocked,
		blockedDevice: port.FailureDeviceBlocked,
		unbound:       port.FailureDeviceUnbound,
	} {
		r, err := e.devices.ResolveDevice(ctx, port.ResolveDeviceRequest{DeviceID: id})
		require.NoError(t, err)
		assert.False(t, r.Valid, want)
		assert.Equal(t, want, r.Failure)
	}
}

// Рабочая роль видит только устройства своей организации; служебная роль
// разрешения не может ничего, кроме чтения семи колонок (И-4).
func TestDevices_Isolation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	d, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: e.tenants.A.ID, Serial: "SN-ISO"})
	require.NoError(t, err)

	require.NoError(t, e.pool.InTenantTx(ctx, e.tenants.B.ID, func(tx pgx.Tx) error {
		var n int
		require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM devices.devices WHERE device_id = $1`, d.ID).Scan(&n))
		assert.Zero(t, n, "устройство tenant-A не видно tenant-B")
		return nil
	}))
	// И-4 tenant-isolation.md: колонка room роли разрешения недоступна.
	err = e.pool.InSystemTx(ctx, pg.RoleValidator, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT room FROM devices.devices`)
		return err
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "permission denied")
}

// US-215 (уровень реестра): на пробном тарифе не больше 5 устройств —
// предел из GetPlanLimits, число — привязанные устройства организации
// (у каждой организации фикстуры уже одно). Шестое — отказ
// QuotaExceeded (429), предел другой организации не затронут.
func TestRegister_DeviceLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	for i := range 4 {
		_, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: e.tenants.A.ID, Serial: "SN-LIM-" + string(rune('1'+i))})
		require.NoError(t, err, i)
	}
	_, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: e.tenants.A.ID, Serial: "SN-LIM-6"})
	require.ErrorIs(t, err, domain.ErrDeviceLimit)
	assert.True(t, apperr.Is(err, apperr.QuotaExceeded))
	assert.Contains(t, err.Error(), "предел тарифа — 5")

	_, err = e.registry.Register(ctx, registry.RegisterRequest{TenantID: e.tenants.B.ID, Serial: "SN-LIM-B"})
	require.NoError(t, err, "у другой организации свой предел")
}

// Копия статуса организации у устройств (И-4, tenant.status.changed):
// обновляются только устройства этой организации; «ожидает оплаты» приём
// показаний не останавливает (14-pricing-model.md, раздел 3).
func TestUpdateTenantStatus(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	n, err := e.status.UpdateTenantStatus(ctx, e.tenants.A.ID, domain.TenantStatusPendingPayment)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	again, err := e.status.UpdateTenantStatus(ctx, e.tenants.A.ID, domain.TenantStatusPendingPayment)
	require.NoError(t, err)
	assert.Zero(t, again, "повтор события ничего не меняет")

	var a, b string
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT tenant_status FROM devices.devices WHERE device_id = $1`, e.tenants.A.DeviceIDs[0]).Scan(&a))
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT tenant_status FROM devices.devices WHERE device_id = $1`, e.tenants.B.DeviceIDs[0]).Scan(&b))
	assert.Equal(t, "PENDING_PAYMENT", a)
	assert.Equal(t, "TRIAL", b, "устройства другой организации не затронуты")

	r, err := e.devices.ResolveDevice(ctx, port.ResolveDeviceRequest{DeviceID: e.tenants.A.DeviceIDs[0]})
	require.NoError(t, err)
	assert.True(t, r.Valid, "показания принимаются и в «ожидает оплаты»")

	_, err = e.status.UpdateTenantStatus(ctx, e.tenants.A.ID, domain.TenantStatus("SUSPENDED_NONPAYMENT"))
	require.NoError(t, err)
	r, err = e.devices.ResolveDevice(ctx, port.ResolveDeviceRequest{DeviceID: e.tenants.A.DeviceIDs[0]})
	require.NoError(t, err)
	assert.Equal(t, port.FailureTenantSuspended, r.Failure)
}
