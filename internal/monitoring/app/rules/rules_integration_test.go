//go:build integration

package rules_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	devicemocks "alveola/internal/device/identity/port/mocks"
	"alveola/internal/monitoring/adapter/repo"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/app/rules"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// env — менеджер правил на базе теста; устройства и пределы — моки
// портов: устройство «своё», если тест добавил его в owned, предел —
// limit правил на устройство.
type env struct {
	pool    *pg.Pool
	admin   *pgx.Conn
	clock   *clock.Fake
	m       *rules.Manager
	tenant  uuid.UUID
	mu      sync.Mutex
	owned   map[uuid.UUID]bool
	limit   int32
	limitsE error
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := t.Context()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 16})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(ctx, db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })

	e := &env{pool: pool, admin: admin, clock: clock.NewFake(time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)),
		tenant: uuid.New(), owned: map[uuid.UUID]bool{}, limit: 3}
	devices := devicemocks.NewDeviceRegistry(t)
	devices.EXPECT().GetDevice(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.GetDeviceRequest) (deviceport.GetDeviceResponse, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			if req.TenantID != e.tenant || !e.owned[req.DeviceID] {
				return deviceport.GetDeviceResponse{}, apperr.Wrap(apperr.NotFound, errors.New("устройство не найдено"))
			}
			return deviceport.GetDeviceResponse{Device: deviceport.Device{DeviceID: req.DeviceID, TenantID: req.TenantID}}, nil
		}).Maybe()
	limits := tenantmocks.NewTenant(t)
	limits.EXPECT().GetPlanLimits(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, _ tenantport.GetPlanLimitsRequest) (tenantport.GetPlanLimitsResponse, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			return tenantport.GetPlanLimitsResponse{RulesPerDeviceLimit: e.limit}, e.limitsE
		}).Maybe()
	r := repo.New()
	events, err := inproc.OutboxPublisher(outbox.Table("rules"), e.clock)
	require.NoError(t, err)
	e.m = rules.New(pool, r, devices, limits, alerts.New(alerts.Deps{Pool: pool, Rules: r, States: r, Alerts: r, Events: events,
		Clock: e.clock}), e.clock)
	// Событие порога предупреждения (R1.6.5) — в rules.outbox.
	e.m.SetEvents(events)
	return e
}

// device — устройство организации теста.
func (e *env) device() uuid.UUID {
	e.mu.Lock()
	defer e.mu.Unlock()
	id := uuid.New()
	e.owned[id] = true
	return id
}

func (e *env) create(t *testing.T, device uuid.UUID) (port.ThresholdRule, error) {
	t.Helper()
	resp, err := e.m.CreateRule(t.Context(), port.CreateRuleRequest{TenantID: e.tenant, DeviceID: device,
		Metric: port.RuleMetricCO2PPM, Operator: port.OperatorGT, Value: 1000})
	return resp.Rule, err
}

// US-501 (уровень модуля): правило устройства сохраняется с умолчаниями
// необязательных полей (выдержка 60 с, период 900 с, гистерезис по
// оператору, критичность WARNING) и читается тем же; версия — в ETag.
func TestCreateRule_DefaultsAndGet(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	device := e.device()
	created, err := e.create(t, device)
	require.NoError(t, err)
	assert.Equal(t, byte(7), byte(created.RuleID.Version()), "идентификатор — UUIDv7")
	assert.Equal(t, port.ThresholdRule{
		RuleID: created.RuleID, TenantID: e.tenant, DeviceID: device, Metric: port.RuleMetricCO2PPM,
		Operator: port.OperatorGT, Value: 1000, Scope: port.RuleScopeDevice, ForDurationSec: 60, RepeatIntervalSec: 900,
		Severity: port.RuleSeverityWarning, Enabled: true, CreatedAt: e.clock.Now(), UpdatedAt: e.clock.Now(),
		ETag: created.ETag,
	}, created)

	got, err := e.m.GetRule(t.Context(), port.GetRuleRequest{RuleID: created.RuleID, TenantID: e.tenant})
	require.NoError(t, err)
	assert.Equal(t, created, got.Rule)

	// Выдержка 0 и явный гистерезис 0 — законные значения, а не «не
	// задано» (FR-21a).
	zeroSec, zero := int32(0), 0.0
	resp, err := e.m.CreateRule(t.Context(), port.CreateRuleRequest{TenantID: e.tenant, DeviceID: device,
		Metric: port.RuleMetricTemperatureC, Operator: port.OperatorLT, Value: -5, HysteresisValue: &zero,
		ForDurationSec: &zeroSec, RepeatIntervalSec: &zeroSec, Severity: port.RuleSeverityCritical})
	require.NoError(t, err)
	assert.Zero(t, resp.Rule.ForDurationSec)
	assert.Zero(t, resp.Rule.RepeatIntervalSec)
	require.NotNil(t, resp.Rule.HysteresisValue)
	assert.Zero(t, *resp.Rule.HysteresisValue)

	// Правило другой организации не видно: тот же ответ, что для
	// несуществующего (FR-51).
	_, err = e.m.GetRule(t.Context(), port.GetRuleRequest{RuleID: created.RuleID, TenantID: uuid.New()})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
	_, err = e.m.GetRule(t.Context(), port.GetRuleRequest{RuleID: uuid.New(), TenantID: e.tenant})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
}

// Устройство чужой организации и несуществующее — 404 до проверки квоты;
// нарушение инвариантов — 422 с полями; правила площадки — 404 (площадок
// до R1.3 нет). Ни одно правило не записано.
func TestCreateRule_Rejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, err := e.create(t, uuid.New())
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))

	device := e.device()
	h := 1200.0
	_, err = e.m.CreateRule(t.Context(), port.CreateRuleRequest{TenantID: e.tenant, DeviceID: device,
		Metric: port.RuleMetricCO2PPM, Operator: port.OperatorGT, Value: 1000, HysteresisValue: &h})
	require.Error(t, err)
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err))
	assert.Equal(t, "/hysteresisValue", apperr.ViolationsOf(err)[0].Pointer)

	_, err = e.m.CreateRule(t.Context(), port.CreateRuleRequest{TenantID: e.tenant, Scope: port.RuleScopeSite,
		SiteID: uuid.New(), Metric: port.RuleMetricCO2PPM, Operator: port.OperatorGT, Value: 1000})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))

	var n int
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT count(*) FROM rules.rules`).Scan(&n))
	assert.Zero(t, n)
}

// FR-24: предел правил — на устройство (из GetPlanLimits); четвёртое
// правило при пределе 3 — 429 quota-exceeded с ресурсом rules, занятым
// и пределом; другое устройство той же организации — своя квота;
// удаление освобождает место.
func TestCreateRule_QuotaPerDevice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	device, other := e.device(), e.device()
	var last port.ThresholdRule
	for range 3 {
		r, err := e.create(t, device)
		require.NoError(t, err)
		last = r
	}
	_, err := e.create(t, device)
	require.Error(t, err)
	assert.Equal(t, apperr.QuotaExceeded, apperr.KindOf(err))
	q, ok := apperr.QuotaOf(err)
	require.True(t, ok)
	assert.Equal(t, apperr.Quota{Resource: "rules", Current: 3, Limit: 3}, q)

	_, err = e.create(t, other)
	require.NoError(t, err, "квота другого устройства не занята")

	_, err = e.m.DeleteRule(t.Context(), port.DeleteRuleRequest{RuleID: last.RuleID, TenantID: e.tenant})
	require.NoError(t, err)
	_, err = e.create(t, device)
	require.NoError(t, err, "удалённое правило места не занимает")

	usage, err := e.m.CountRules(t.Context(), port.CountRulesRequest{TenantID: e.tenant})
	require.NoError(t, err)
	assert.Equal(t, port.CountRulesResponse{TotalRuleCount: 4, MaxRulesOnSingleDevice: 3}, usage)
}

// TC-FR24-03: параллельные создания при остатке квоты в одно правило дают
// ровно одно созданное правило и отказы остальным — подсчёт и вставка
// под консультативной блокировкой устройства в одной транзакции.
func TestCreateRule_TC_FR24_03_ConcurrentLastSlot(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	device := e.device()
	for range 2 {
		_, err := e.create(t, device)
		require.NoError(t, err)
	}
	const parallel = 8
	var (
		wg               sync.WaitGroup
		created, refused int
		mu               sync.Mutex
	)
	start := make(chan struct{})
	for range parallel {
		wg.Go(func() {
			<-start
			_, err := e.create(t, device)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				created++
			case apperr.KindOf(err) == apperr.QuotaExceeded:
				refused++
			default:
				t.Errorf("неожиданная ошибка: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()
	assert.Equal(t, 1, created, "ровно одно правило сверх двух")
	assert.Equal(t, parallel-1, refused)
	var n int
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT count(*) FROM rules.rules WHERE device_id = $1`, device).Scan(&n))
	assert.Equal(t, 3, n, "предел не превышен")
}

// Отказ источника пределов — отказ операции (503), а не «разрешить по
// умолчанию» (10c/02, quotaOwnershipRule).
func TestCreateRule_LimitsUnavailable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	device := e.device()
	e.limitsE = errors.New("tenant: соединение отклонено")
	_, err := e.create(t, device)
	assert.Equal(t, apperr.Unavailable, apperr.KindOf(err))
}

// FR-52: изменение — только поля маски, под сверкой версии: устаревшая
// версия — 412, без маски — 422, нарушение инварианта нового состояния —
// 422; новая версия — в ответе.
func TestUpdateRule(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	device := e.device()
	created, err := e.create(t, device)
	require.NoError(t, err)

	e.clock.Advance(time.Minute)
	resp, err := e.m.UpdateRule(t.Context(), port.UpdateRuleRequest{RuleID: created.RuleID, TenantID: e.tenant,
		Rule: port.ThresholdRule{Value: 1200, Enabled: false}, UpdateMask: []string{port.FieldValue}, IfMatch: created.ETag})
	require.NoError(t, err)
	assert.InDelta(t, 1200, resp.Rule.Value, 0)
	assert.True(t, resp.Rule.Enabled, "enabled вне маски не меняется")
	assert.Equal(t, e.clock.Now(), resp.Rule.UpdatedAt)
	assert.NotEqual(t, created.ETag, resp.Rule.ETag)

	_, err = e.m.UpdateRule(t.Context(), port.UpdateRuleRequest{RuleID: created.RuleID, TenantID: e.tenant,
		Rule: port.ThresholdRule{Value: 900}, UpdateMask: []string{port.FieldValue}, IfMatch: created.ETag})
	assert.Equal(t, apperr.PreconditionFailed, apperr.KindOf(err), "изменение по устаревшей версии")

	_, err = e.m.UpdateRule(t.Context(), port.UpdateRuleRequest{RuleID: created.RuleID, TenantID: e.tenant})
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err))

	h := 1300.0
	_, err = e.m.UpdateRule(t.Context(), port.UpdateRuleRequest{RuleID: created.RuleID, TenantID: e.tenant,
		Rule: port.ThresholdRule{HysteresisValue: &h}, UpdateMask: []string{port.FieldHysteresisValue}})
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err), "гистерезис выше нового порога 1200 при gt")

	_, err = e.m.UpdateRule(t.Context(), port.UpdateRuleRequest{RuleID: created.RuleID, TenantID: uuid.New(),
		Rule: port.ThresholdRule{Value: 900}, UpdateMask: []string{port.FieldValue}})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err), "правило чужой организации")
}

// Удаление мягкое: строка остаётся (журнал тревог ссылается на правило),
// из чтения и перечня правило исчезает, состояние оценки удалено в той же
// транзакции; повторное удаление — 404.
func TestDeleteRule(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	device := e.device()
	created, err := e.create(t, device)
	require.NoError(t, err)
	_, err = e.admin.Exec(t.Context(), `
		INSERT INTO rules.rule_eval_state (tenant_id, rule_id, device_id, phase, since_at, updated_at)
		VALUES ($1, $2, $3, 'PENDING', now(), now())`, e.tenant, created.RuleID, device)
	require.NoError(t, err)

	resp, err := e.m.DeleteRule(t.Context(), port.DeleteRuleRequest{RuleID: created.RuleID, TenantID: e.tenant})
	require.NoError(t, err)
	assert.True(t, resp.Deleted)
	var deleted bool
	require.NoError(t, e.admin.QueryRow(t.Context(),
		`SELECT deleted_at IS NOT NULL FROM rules.rules WHERE rule_id = $1`, created.RuleID).Scan(&deleted))
	assert.True(t, deleted)
	var states int
	require.NoError(t, e.admin.QueryRow(t.Context(),
		`SELECT count(*) FROM rules.rule_eval_state WHERE rule_id = $1`, created.RuleID).Scan(&states))
	assert.Zero(t, states)

	_, err = e.m.GetRule(t.Context(), port.GetRuleRequest{RuleID: created.RuleID, TenantID: e.tenant})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
	_, err = e.m.DeleteRule(t.Context(), port.DeleteRuleRequest{RuleID: created.RuleID, TenantID: e.tenant})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
	list, err := e.m.ListRules(t.Context(), port.ListRulesRequest{TenantID: e.tenant})
	require.NoError(t, err)
	assert.Empty(t, list.Rules)
}

// Перечень: новые первыми, постранично по курсору, с фильтром
// устройства; непустой фильтр площадок не выбирает правила устройств
// (площадок у устройств до R1.3 нет); правила другой организации не
// видны.
func TestListRules(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	d1, d2 := e.device(), e.device()
	var ids []uuid.UUID
	for _, d := range []uuid.UUID{d1, d1, d2} {
		r, err := e.create(t, d)
		require.NoError(t, err)
		ids = append(ids, r.RuleID)
	}
	of := func(r port.ListRulesResponse) []uuid.UUID {
		var out []uuid.UUID
		for _, rule := range r.Rules {
			out = append(out, rule.RuleID)
		}
		return out
	}
	page1, err := e.m.ListRules(t.Context(), port.ListRulesRequest{TenantID: e.tenant, Page: port.PageRequest{Limit: 2}})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{ids[2], ids[1]}, of(page1))
	require.NotEmpty(t, page1.Page.NextCursor)
	page2, err := e.m.ListRules(t.Context(), port.ListRulesRequest{TenantID: e.tenant,
		Page: port.PageRequest{Limit: 2, Cursor: page1.Page.NextCursor}})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{ids[0]}, of(page2))
	assert.Empty(t, page2.Page.NextCursor)

	byDevice, err := e.m.ListRules(t.Context(), port.ListRulesRequest{TenantID: e.tenant, DeviceID: d1})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{ids[1], ids[0]}, of(byDevice))
	bySite, err := e.m.ListRules(t.Context(), port.ListRulesRequest{TenantID: e.tenant, SiteIDs: []uuid.UUID{uuid.New()}})
	require.NoError(t, err)
	assert.Empty(t, bySite.Rules)
	foreign, err := e.m.ListRules(t.Context(), port.ListRulesRequest{TenantID: uuid.New()})
	require.NoError(t, err)
	assert.Empty(t, foreign.Rules)

	_, err = e.m.ListRules(t.Context(), port.ListRulesRequest{TenantID: e.tenant, Page: port.PageRequest{Cursor: "x"}})
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err))
}

// Экземпляр без портов устройств и пределов (отчёт об использовании
// модуля tenant) считает правила, но не создаёт их.
func TestManager_ReadOnlyInstance(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ro := rules.New(e.pool, repo.New(), nil, nil, nil, e.clock)
	_, err := ro.CreateRule(t.Context(), port.CreateRuleRequest{TenantID: e.tenant, DeviceID: e.device(),
		Metric: port.RuleMetricCO2PPM, Operator: port.OperatorGT, Value: 1000})
	assert.Equal(t, apperr.Unavailable, apperr.KindOf(err))
	usage, err := ro.CountRules(t.Context(), port.CountRulesRequest{TenantID: e.tenant})
	require.NoError(t, err)
	assert.Equal(t, port.CountRulesResponse{}, usage)
}

// R0.7.3: удаление правила закрывает его открытые тревоги основанием
// RULE_DELETED в той же транзакции и публикует AlertStateChanged (актор
// SYSTEM) с номером события больше, чем у срабатывания; закрытые прежде
// тревоги не трогаются.
func TestDeleteRule_ClosesOpenAlerts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	device := e.device()
	created, err := e.create(t, device)
	require.NoError(t, err)
	open, closed := uuid.New(), uuid.New()
	for _, a := range []struct {
		id         uuid.UUID
		state, res any
	}{{open, "FIRING", nil}, {closed, "RESOLVED", "MANUAL"}} {
		resolvedAt := any(nil)
		if a.res != nil {
			resolvedAt = time.Now()
		}
		_, err := e.admin.Exec(t.Context(), `
			INSERT INTO rules.alerts (alert_id, tenant_id, device_id, rule_id, kind, state, resolution, dedup_key, severity,
			                          metric, value, threshold, seq, triggered_at, resolved_at)
			VALUES ($1, $2, $3, $4, 'THRESHOLD_BREACH', $5, $6, $7, 'WARNING', 'CO2_PPM', 1200, 1000,
			        nextval('rules.alert_event_seq'), now(), $8)`,
			a.id, e.tenant, device, created.RuleID, a.state, a.res, a.id.String(), resolvedAt)
		require.NoError(t, err)
	}
	var seqBefore int64
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT seq FROM rules.alerts WHERE alert_id = $1`, open).Scan(&seqBefore))

	_, err = e.m.DeleteRule(t.Context(), port.DeleteRuleRequest{RuleID: created.RuleID, TenantID: e.tenant})
	require.NoError(t, err)
	var (
		state, resolution string
		seq               int64
	)
	require.NoError(t, e.admin.QueryRow(t.Context(),
		`SELECT state, resolution, seq FROM rules.alerts WHERE alert_id = $1`, open).Scan(&state, &resolution, &seq))
	assert.Equal(t, "RESOLVED", state)
	assert.Equal(t, "RULE_DELETED", resolution)
	assert.Greater(t, seq, seqBefore)
	require.NoError(t, e.admin.QueryRow(t.Context(),
		`SELECT resolution FROM rules.alerts WHERE alert_id = $1`, closed).Scan(&resolution))
	assert.Equal(t, "MANUAL", resolution, "закрытая тревога не меняется")

	var payload []byte
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT payload FROM rules.outbox WHERE relation_key = $1 AND event_type = 'alveola.alert.v1.AlertStateChanged'`,
		open.String()).Scan(&payload))
	var ev port.AlertStateChangedEvent
	require.NoError(t, json.Unmarshal(payload, &ev))
	assert.Equal(t, seq, ev.Seq)
	assert.Equal(t, "RESOLVED", ev.Payload.State)
	require.NotNil(t, ev.Payload.Resolution)
	assert.Equal(t, "RULE_DELETED", *ev.Payload.Resolution)
	assert.Equal(t, "SYSTEM", ev.Payload.ActorType)
	assert.Nil(t, ev.Payload.ActorID)
}

// FR-12, R1.6.5: правило, переведшее занятое на устройстве через порог
// 80 % предела, пишет usage.threshold.reached в rules.outbox в той же
// транзакции — с ресурсом rules, занятым, пределом и устройством. При
// пределе 5 порог пересекает четвёртое правило (80 %); третье и пятое
// события не дают; на другом устройстве счёт свой.
func TestCreateRule_WarningThresholdEvent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.mu.Lock()
	e.limit = 5
	e.mu.Unlock()
	device, other := e.device(), e.device()
	for range 5 {
		_, err := e.create(t, device)
		require.NoError(t, err)
	}
	for range 3 {
		_, err := e.create(t, other)
		require.NoError(t, err)
	}
	rows, err := e.admin.Query(t.Context(), `
		SELECT payload FROM rules.outbox WHERE topic = 'usage.threshold.reached.v1' AND tenant_id = $1`, e.tenant)
	require.NoError(t, err)
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	require.Len(t, payloads, 1, "одно пересечение порога")
	var ev tenantport.UsageThresholdReached
	require.NoError(t, json.Unmarshal(payloads[0], &ev))
	assert.Equal(t, tenantport.UsageResourceRules, ev.Resource)
	assert.Equal(t, int32(4), ev.Current)
	assert.Equal(t, int32(5), ev.Limit)
	require.NotNil(t, ev.DeviceID)
	assert.Equal(t, device, *ev.DeviceID)
}

// Создание, изменение и удаление правила пишут rules.changed в rules.outbox
// в транзакции изменения (06-data-contracts.md, раздел 3.7f; R2.5.4): по
// событиям Tenant Management ведёт проекцию занятого правилами. Момент
// события — момент изменения правила, устройство — у создания и изменения.
func TestRulesChangedEvents(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	device := e.device()
	created, err := e.create(t, device)
	require.NoError(t, err)
	e.clock.Advance(time.Minute)
	updated, err := e.m.UpdateRule(t.Context(), port.UpdateRuleRequest{RuleID: created.RuleID, TenantID: e.tenant,
		Rule: port.ThresholdRule{Enabled: false}, UpdateMask: []string{port.FieldEnabled}})
	require.NoError(t, err)
	e.clock.Advance(time.Minute)
	_, err = e.m.DeleteRule(t.Context(), port.DeleteRuleRequest{RuleID: created.RuleID, TenantID: e.tenant})
	require.NoError(t, err)

	rows, err := e.admin.Query(t.Context(), `
		SELECT payload FROM rules.outbox WHERE topic = 'rules.changed.v1' AND tenant_id = $1 ORDER BY seq`, e.tenant)
	require.NoError(t, err)
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	require.Len(t, payloads, 3)
	evs := make([]port.RulesChanged, len(payloads))
	for i, p := range payloads {
		require.NoError(t, json.Unmarshal(p, &evs[i]))
		assert.Equal(t, created.RuleID, evs[i].RuleID)
		assert.Equal(t, e.tenant, evs[i].TenantID)
	}
	assert.Equal(t, []string{port.RuleCreated, port.RuleUpdated, port.RuleDeleted},
		[]string{evs[0].Change, evs[1].Change, evs[2].Change})
	require.NotNil(t, evs[0].DeviceID)
	assert.Equal(t, device, *evs[0].DeviceID)
	assert.True(t, evs[0].Enabled)
	assert.False(t, evs[1].Enabled)
	assert.Equal(t, created.CreatedAt.Truncate(time.Millisecond), evs[0].ChangedAt.Time)
	assert.Equal(t, updated.Rule.UpdatedAt.Truncate(time.Millisecond), evs[1].ChangedAt.Time)
	assert.Nil(t, evs[2].DeviceID, "удаление правило не читает")
	assert.Equal(t, e.clock.Now().Truncate(time.Millisecond), evs[2].ChangedAt.Time)
}
