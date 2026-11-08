//go:build integration

package app_test

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	"alveola/internal/tenant/adapter/repo"
	"alveola/internal/tenant/app"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

type env struct {
	db     testkit.PostgresDB
	pool   *pg.Pool
	clock  *clock.Fake
	cipher *crypto.Cipher
	// emails — поле адреса учётной записи (R0.10.8): тесты читают
	// шифротекст из строк и открывают его.
	emails *crypto.Field
	svc    *app.Service
	// devices — занятое устройствами по организациям (порт Device
	// Identity в отчёте об использовании, R0.4.12).
	devices *fakeDevices
	// rules — занятое правилами (порт Monitoring & Rules, R0.7.1).
	rules *fakeRules
}

// fakeDevices — quota.Devices: число привязанных устройств, заданное
// тестом (устройства — в схеме другого модуля, и модуль tenant видит их
// только через порт).
type fakeDevices struct {
	mu    sync.Mutex
	count map[uuid.UUID]int32
	// onSite — устройства, закреплённые за площадкой (R1.3.5).
	onSite map[uuid.UUID][]uuid.UUID
}

// place закрепляет устройства за площадкой site.
func (f *fakeDevices) place(site uuid.UUID, devices ...uuid.UUID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onSite[site] = devices
}

func (f *fakeDevices) ListDevices(_ context.Context, req deviceport.ListDevicesRequest) (deviceport.ListDevicesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out deviceport.ListDevicesResponse
	for _, site := range req.SiteFilter.SiteIDs {
		for _, d := range f.onSite[site] {
			out.Devices = append(out.Devices, deviceport.Device{DeviceID: d, TenantID: req.TenantID, SiteID: site})
		}
	}
	return out, nil
}

func (f *fakeDevices) set(tenant uuid.UUID, n int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count[tenant] = n
}

func (f *fakeDevices) CountDevices(_ context.Context, req deviceport.CountDevicesRequest) (deviceport.CountDevicesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := deviceport.CountDevicesResponse{BoundCount: f.count[req.TenantID], SiteCounts: map[uuid.UUID]int32{}}
	for _, site := range req.SiteIDs {
		resp.SiteCounts[site] = int32(len(f.onSite[site])) // #nosec G115 -- тест: единицы устройств
	}
	return resp, nil
}

// fakeRules — quota.Rules: занятое правилами, заданное тестом (правила —
// в схеме модуля monitoring, решение Р-11).
type fakeRules struct {
	mu    sync.Mutex
	count map[uuid.UUID]monitoringport.CountRulesResponse
	// onSite — правила площадки (R1.3.5).
	onSite map[uuid.UUID][]uuid.UUID
}

func (f *fakeRules) ListRules(_ context.Context, req monitoringport.ListRulesRequest) (monitoringport.ListRulesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out monitoringport.ListRulesResponse
	for _, site := range req.SiteIDs {
		for _, r := range f.onSite[site] {
			out.Rules = append(out.Rules, monitoringport.ThresholdRule{RuleID: r, TenantID: req.TenantID, SiteID: site,
				Scope: monitoringport.RuleScopeSite})
		}
	}
	return out, nil
}

func (f *fakeRules) set(tenant uuid.UUID, total, maxPerDevice int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count[tenant] = monitoringport.CountRulesResponse{TotalRuleCount: total, MaxRulesOnSingleDevice: maxPerDevice}
}

func (f *fakeRules) CountRules(_ context.Context, req monitoringport.CountRulesRequest) (monitoringport.CountRulesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count[req.TenantID], nil
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	// Отсчёт — от текущего времени, а не от фиксированной даты: политика
	// invitation_reader (И-5, R0.4.7) сравнивает expires_at с now() базы,
	// и приглашение, выданное «в прошлом», для базы было бы просрочено.
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	// События записываются в tenants.outbox; передавать их подписчикам
	// здесь некому — проверяется сама запись.
	events, err := inproc.OutboxPublisher(outbox.Table("tenants"), clk)
	require.NoError(t, err)
	// Отношения движка авторизации — в ту же таблицу (R1.3.2).
	relations, err := relation.NewWriter(outbox.Table("tenants"), clk)
	require.NoError(t, err)
	// Ключ запечатывания токенов приглашений (R0.4.7).
	cipher, err := crypto.New([]byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)
	// Адреса участников и приглашений — шифротекстом ключом организации
	// и имитовставкой (FR-28c, R0.10.8).
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(pool))
	require.NoError(t, err)
	mac, err := crypto.NewMAC(testkit.TestHMACKey)
	require.NoError(t, err)
	emails := crypto.NewField(keys, mac, domain.AccountEmailField)
	devices := &fakeDevices{count: map[uuid.UUID]int32{}, onSite: map[uuid.UUID][]uuid.UUID{}}
	rules := &fakeRules{count: map[uuid.UUID]monitoringport.CountRulesResponse{}, onSite: map[uuid.UUID][]uuid.UUID{}}
	return &env{
		db:      db,
		pool:    pool,
		clock:   clk,
		cipher:  cipher,
		emails:  emails,
		devices: devices,
		rules:   rules,
		svc: app.New(app.Deps{
			Pool: pool, Tenants: repo.NewTenantRepo(), Members: repo.NewMemberRepo(),
			Invitations: repo.NewInvitationRepo(), Sites: repo.NewSiteRepo(), SiteRoles: repo.NewSiteRoleRepo(), Plans: domain.DefaultPlanCatalog(),
			Devices: devices, DeviceUsage: devices, Rules: rules, RuleUsage: rules, DataRequests: repo.NewDataRequestRepo(),
			Events: events, Relations: relations,
			Sealer: cipher, Emails: emails, Clock: clk, Logger: slog.New(slog.DiscardHandler),
		}),
	}
}

// Результат задачи R0.3.1: организация создаётся служебной командой и
// существует в схеме tenants под RLS.
func TestCreateTenant_PersistsUnderRLS(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()

	created, err := e.svc.CreateTenant(ctx, port.CreateTenantRequest{Name: "Школа № 5"})
	require.NoError(t, err)
	tn := created.Tenant
	assert.Equal(t, byte(7), byte(tn.TenantID.Version()), "идентификатор — UUIDv7")
	assert.Equal(t, port.PlanTrial, tn.Plan, "тариф по умолчанию — PLAN_TRIAL")
	assert.Equal(t, port.StatusTrial, tn.Status)
	assert.Equal(t, e.clock.Now().Add(14*24*time.Hour), tn.TrialEndsAt)

	got, err := e.svc.GetTenant(ctx, port.GetTenantRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, tn, got.Tenant)

	// Строка видна только в контексте своей организации: без контекста и
	// в контексте другой организации выборка пуста.
	require.NoError(t, e.pool.InTenantTx(ctx, uuid.New(), func(tx pgx.Tx) error {
		var n int
		require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM tenants.tenants`).Scan(&n))
		assert.Zero(t, n, "в контексте другой организации строка не видна")
		return nil
	}))
	require.NoError(t, e.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		var n int
		require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM tenants.tenants`).Scan(&n))
		assert.Zero(t, n, "без контекста организации строки не видны")
		return nil
	}))
}

// Чужая и несуществующая организация неразличимы: NotFound (FR-51).
func TestGetTenant_UnknownIsNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, err := e.svc.GetTenant(t.Context(), port.GetTenantRequest{TenantID: uuid.New()})
	require.ErrorIs(t, err, domain.ErrTenantNotFound)
	assert.True(t, apperr.Is(err, apperr.NotFound))

	_, err = e.svc.GetPlanLimits(t.Context(), port.GetPlanLimitsRequest{TenantID: uuid.New()})
	assert.True(t, apperr.Is(err, apperr.NotFound))

	_, err = e.svc.GetTenant(t.Context(), port.GetTenantRequest{})
	assert.True(t, apperr.Is(err, apperr.Invalid), "пустой идентификатор — ошибка входа")
}

func TestCreateTenant_InvalidInput(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, err := e.svc.CreateTenant(t.Context(), port.CreateTenantRequest{Name: " "})
	require.ErrorIs(t, err, domain.ErrInvalidName)
	assert.True(t, apperr.Is(err, apperr.Invalid))
	require.Len(t, apperr.ViolationsOf(err), 1)
	assert.Equal(t, "/name", apperr.ViolationsOf(err)[0].Pointer)

	_, err = e.svc.CreateTenant(t.Context(), port.CreateTenantRequest{Name: "x", Plan: "GOLD"})
	require.ErrorIs(t, err, domain.ErrUnknownPlan)
	assert.True(t, apperr.Is(err, apperr.Invalid))
}

// GetPlanLimits отдаёт пределы тарифа; неистёкшее расширение их
// перекрывает, истёкшее — нет (срок сравнивается с часами сервиса).
func TestGetPlanLimits_TariffAndOverride(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()

	created, err := e.svc.CreateTenant(ctx, port.CreateTenantRequest{Name: "Завод", Plan: port.PlanBasic})
	require.NoError(t, err)
	id := created.Tenant.TenantID
	assert.Equal(t, port.StatusActive, created.Tenant.Status)

	limits, err := e.svc.GetPlanLimits(ctx, port.GetPlanLimitsRequest{TenantID: id})
	require.NoError(t, err)
	assert.Equal(t, port.GetPlanLimitsResponse{
		Plan: port.PlanBasic, DeviceLimit: 10, RulesPerDeviceLimit: 3, UserLimit: 5, SiteLimit: 1,
		HistoryRetentionDays: 90, AvailableChannels: []port.Channel{port.ChannelEmail, port.ChannelPush},
	}, limits)

	// Расширение устанавливает консоль поддержки (SetCustomLimitOverride,
	// R1); здесь — прямой записью суперпользователем.
	expires := e.clock.Now().Add(24 * time.Hour)
	admin, err := pgx.Connect(ctx, e.db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	_, err = admin.Exec(ctx, `
		UPDATE tenants.tenants
		SET custom_limit_override = jsonb_build_object(
		    'device_limit', 40, 'history_retention_days', 180, 'reason_code', 'PILOT',
		    'granted_by', jsonb_build_object('type', 'PLATFORM_OPERATOR', 'id', 'op-1'),
		    'expires_at', $2::timestamptz)
		WHERE tenant_id = $1`, id, expires)
	require.NoError(t, err)

	limits, err = e.svc.GetPlanLimits(ctx, port.GetPlanLimitsRequest{TenantID: id})
	require.NoError(t, err)
	assert.True(t, limits.LimitsOverridden)
	assert.Equal(t, expires, limits.OverrideExpiresAt)
	assert.Equal(t, int32(40), limits.DeviceLimit)
	assert.Equal(t, int32(180), limits.HistoryRetentionDays)
	assert.Equal(t, int32(5), limits.UserLimit, "не переопределённый предел — из тарифа")

	e.clock.Advance(25 * time.Hour)
	limits, err = e.svc.GetPlanLimits(ctx, port.GetPlanLimitsRequest{TenantID: id})
	require.NoError(t, err)
	assert.False(t, limits.LimitsOverridden, "истёкшее расширение не действует")
	assert.Equal(t, int32(10), limits.DeviceLimit)
}

// Ограничения таблицы отвергают противоречивую строку даже в обход
// прикладного слоя: пробный тариф без даты окончания.
func TestTenantsTable_Constraints(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	id := uuid.New()
	err := e.pool.InTenantTx(ctx, id, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO tenants.tenants (tenant_id, name, plan, status)
			VALUES ($1, 'x', 'TRIAL', 'TRIAL')`, id)
		return err
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tenants_trial_ends_check")

	// Строка другой организации отвергается политикой WITH CHECK.
	err = e.pool.InTenantTx(ctx, id, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO tenants.tenants (tenant_id, name, plan, status)
			VALUES ($1, 'x', 'BASIC', 'ACTIVE')`, uuid.New())
		return err
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "row-level security")
}
