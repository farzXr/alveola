//go:build isolation

package isolation

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	devicerepo "alveola/internal/device/identity/adapter/repo"
	devicerelations "alveola/internal/device/identity/app/relations"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/authz/permify/graph"
	"alveola/internal/platform/authz/permify/outboxsink"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/testkit"
	tenantrepo "alveola/internal/tenant/adapter/repo"
	tenantrelations "alveola/internal/tenant/app/relations"
)

// driftStand — фикстура двух организаций, Permify, публикаторы отношений
// обеих таблиц и сверки модулей tenant и device, как в процессах
// alveola outbox-publisher (R1.3.2, R1.3.4), и реализация порта движком.
type driftStand struct {
	*env
	client     *permify.Client
	authorizer authz.Authorizer
	publishers []*outbox.Publisher
	reconciler *outbox.Reconciler
	reader     *sdkmetric.ManualReader
}

func newDriftStand(t *testing.T) *driftStand {
	t.Helper()
	e := newEnv(t, 6)
	client := testkit.Permify(t).Client(t)
	cipher, err := crypto.New(bytes.Repeat([]byte{9}, crypto.KeySize))
	require.NoError(t, err)
	dlq, err := msgbus.NewFailedMessages(e.pool, cipher, clock.System{}, sdkmetric.NewMeterProvider())
	require.NoError(t, err)
	logger := slog.New(slog.DiscardHandler)
	g := graph.New(client)
	s := &driftStand{env: e, client: client, reader: sdkmetric.NewManualReader()}
	var checks []outbox.Check
	for _, tbl := range []struct {
		table    outbox.Table
		entities []string
	}{{tenantrelations.Outbox, []string{permify.TypeOrganization, permify.TypeSite}},
		{devicerelations.Outbox, []string{permify.TypeDevice}}} {
		sink, err := outboxsink.New(client, tbl.table, tbl.entities, dlq, outboxsink.SinkOptions{MeterProvider: sdkmetric.NewMeterProvider()})
		require.NoError(t, err)
		pub, err := outbox.NewPublisher(e.pool, tbl.table, sink, outbox.PublisherOptions{
			Kinds: []outbox.Kind{outbox.KindRelation}, MeterProvider: sdkmetric.NewMeterProvider(),
		})
		require.NoError(t, err)
		s.publishers = append(s.publishers, pub)
	}
	tw, err := relation.NewWriter(tenantrelations.Outbox, clock.System{})
	require.NoError(t, err)
	dw, err := relation.NewWriter(devicerelations.Outbox, clock.System{})
	require.NoError(t, err)
	tc := tenantrelations.New(e.pool, tenantrepo.NewTenantRepo(), tenantrepo.NewMemberRepo(), tenantrepo.NewSiteRepo(),
		tenantrepo.NewSiteRoleRepo(), g, tw, logger)
	dc := devicerelations.New(e.pool, devicerepo.NewDeviceRepo(), g, dw, logger)
	checks = append(checks, outbox.Check{Name: tenantrelations.CheckName, Run: tc.Run},
		outbox.Check{Name: devicerelations.CheckName, Run: dc.Run})
	s.reconciler, err = outbox.NewReconciler(outbox.ReconcilerOptions{Logger: logger,
		MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(s.reader))}, checks...)
	require.NoError(t, err)
	s.authorizer, err = permify.NewAuthorizer(client, sdkmetric.NewMeterProvider())
	require.NoError(t, err)
	return s
}

// reconcile — сверка и публикация исправлений; возвращает число
// расхождений.
func (s *driftStand) reconcile(t *testing.T) int {
	t.Helper()
	n, err := s.reconciler.RunOnce(t.Context())
	require.NoError(t, err)
	for _, p := range s.publishers {
		for range 10 {
			published, err := p.PublishOnce(t.Context())
			require.NoError(t, err)
			if published == 0 {
				break
			}
		}
	}
	return n
}

// access — решение движка, видимое клиенту (authz.Require): nil или 404.
func (s *driftStand) access(t *testing.T, tenant, user uuid.UUID, r authz.Resource) error {
	t.Helper()
	return authz.Require(t.Context(), s.authorizer, authz.Subject{TenantID: tenant, UserID: user}, authz.PermView, r)
}

// Шаг 12 (10-test-strategy.md, раздел 5; риск R-4; NFR-SEC-7): домен и
// движок авторизации рассогласованы — запись источника истины удалена, а
// отношение в движке осталось, и наоборот. В обоих случаях итог —
// СУЖЕНИЕ прав: доступ не предоставляется.
//
//   - Отношение есть в движке, записи в источнике нет (права движка
//     шире): движок отвечает сам и до сверки ещё разрешает
//     (authorization-model.md, раздел 6, строка 2 — «правило "доступ не
//     предоставляется" наблюдаемым свойством делает реконсилятор»). Сверка
//     находит расхождение, считает его в alveola_outbox_drift_total и
//     удаляет лишнее отношение записью с приоритетом отзыва — после неё
//     доступ не предоставляется.
//   - Запись в источнике есть, отношения в движке нет: доступ не
//     предоставляется СРАЗУ (движок отказывает — fail-closed по факту);
//     сверка восстанавливает отношение.
//
// Те же два направления — для ролей организации, принадлежности
// устройств (R1.3.2) и ролей на площадках tenants.user_site_roles
// (R1.3.6): строка роли удалена, а site:S#<роль>@user:U в движке осталось,
// и наоборот.
func TestStep12_DomainEngineDriftNarrowsAccess(t *testing.T) {
	t.Parallel()
	s := newDriftStand(t)
	a, b := s.tenants.A, s.tenants.B
	ownerA, ownerB := a.UserIDs[0], b.UserIDs[0]
	deviceA := a.DeviceIDs[0]

	// Первая сверка переносит в пустой движок отношения, созданные мимо
	// outbox (фикстура пишет таблицы напрямую): владельцы, площадки и
	// устройства обеих организаций.
	assert.True(t, apperr.Is(s.access(t, a.ID, ownerA, authz.Organization(a.ID)), apperr.NotFound),
		"пустой движок — отказ, а не доступ")
	assert.Equal(t, 6, s.reconcile(t), "две роли владельцев, две организации площадок и две организации устройств")
	require.NoError(t, s.access(t, a.ID, ownerA, authz.Organization(a.ID)))
	require.NoError(t, s.access(t, a.ID, ownerA, authz.Device(deviceA)))
	assert.Zero(t, s.reconcile(t), "после исправления расхождений нет")
	assert.True(t, apperr.Is(s.access(t, b.ID, ownerB, authz.Device(deviceA)), apperr.NotFound),
		"устройство чужой организации")

	// 1. Запись источника удалена мимо outbox (участник исключён правкой
	// таблицы), отношение в движке осталось.
	_, err := s.admin.Exec(t.Context(), `UPDATE tenants.users SET status = 'REMOVED' WHERE user_id = $1`, ownerA)
	require.NoError(t, err)
	require.NoError(t, s.access(t, a.ID, ownerA, authz.Organization(a.ID)),
		"до сверки движок отвечает по своему отношению")
	assert.Equal(t, 1, s.reconcile(t))
	assert.True(t, apperr.Is(s.access(t, a.ID, ownerA, authz.Organization(a.ID)), apperr.NotFound),
		"после сверки доступ не предоставляется")
	assert.True(t, apperr.Is(s.access(t, a.ID, ownerA, authz.Device(deviceA)), apperr.NotFound))

	// 2. Отношение удалено в движке мимо outbox, запись источника есть.
	_, err = s.client.Delete(t.Context(), permify.Filter{EntityType: permify.TypeDevice,
		EntityIDs: []string{b.DeviceIDs[0].String()}, Relation: permify.RelOrganization})
	require.NoError(t, err)
	assert.True(t, apperr.Is(s.access(t, b.ID, ownerB, authz.Device(b.DeviceIDs[0])), apperr.NotFound),
		"без отношения в движке доступ не предоставляется сразу")
	require.NoError(t, s.access(t, b.ID, ownerB, authz.Organization(b.ID)), "прочие права владельца не затронуты")
	assert.Equal(t, 1, s.reconcile(t))
	require.NoError(t, s.access(t, b.ID, ownerB, authz.Device(b.DeviceIDs[0])), "сверка восстановила отношение")

	// 3–4. Роль на площадке (R1.3.6) у участника без роли уровня
	// организации: доступ к площадке — только через неё.
	engineer, site := uuid.New(), b.SiteIDs[0]
	_, err = s.admin.Exec(t.Context(), `
		INSERT INTO tenants.users (user_id, tenant_id, idp_subject_id, email_ciphertext, email_hmac, status)
		VALUES ($1, $2, $3, '\x00', '\x00', 'ACTIVE')`, engineer, b.ID, engineer.String())
	require.NoError(t, err)
	grant := func() {
		_, err := s.admin.Exec(t.Context(), `
			INSERT INTO tenants.user_site_roles (grant_id, tenant_id, user_id, site_id, role, granted_by_user_id, granted_at)
			VALUES ($1, $2, $3, $4, 'ADMIN', $5, now())`, uuid.New(), b.ID, engineer, site, ownerB)
		require.NoError(t, err)
	}
	grant()
	assert.True(t, apperr.Is(s.access(t, b.ID, engineer, authz.Site(site)), apperr.NotFound),
		"роли нет в движке — доступ не предоставляется сразу")
	assert.Equal(t, 1, s.reconcile(t), "сверка дописала site:S#admin@user:U")
	require.NoError(t, s.access(t, b.ID, engineer, authz.Site(site)))
	assert.True(t, apperr.Is(s.access(t, b.ID, engineer, authz.Organization(b.ID)), apperr.NotFound),
		"роль площадки не открывает организацию целиком")

	// 3. Строка роли удалена мимо outbox — до сверки движок ещё разрешает,
	// после — нет.
	_, err = s.admin.Exec(t.Context(), `DELETE FROM tenants.user_site_roles WHERE user_id = $1`, engineer)
	require.NoError(t, err)
	require.NoError(t, s.access(t, b.ID, engineer, authz.Site(site)), "до сверки движок отвечает по своему отношению")
	assert.Equal(t, 1, s.reconcile(t))
	assert.True(t, apperr.Is(s.access(t, b.ID, engineer, authz.Site(site)), apperr.NotFound),
		"после сверки лишняя роль удалена — права сужены")

	// 4. Отношение роли удалено в движке мимо outbox, строка есть.
	grant()
	assert.Equal(t, 1, s.reconcile(t))
	require.NoError(t, s.access(t, b.ID, engineer, authz.Site(site)))
	_, err = s.client.Delete(t.Context(), permify.Filter{EntityType: permify.TypeSite, EntityIDs: []string{site.String()},
		SubjectType: permify.TypeUser, SubjectIDs: []string{engineer.String()}})
	require.NoError(t, err)
	assert.True(t, apperr.Is(s.access(t, b.ID, engineer, authz.Site(site)), apperr.NotFound),
		"без отношения в движке доступ не предоставляется сразу")
	assert.Equal(t, 1, s.reconcile(t))
	require.NoError(t, s.access(t, b.ID, engineer, authz.Site(site)), "сверка восстановила роль")

	// Каждое расхождение — в метрике сверки (оповещение AL-AUTHZ-DRIFT).
	assert.Equal(t, int64(12), driftTotal(t, s.reader))
}

// driftTotal — сумма счётчика alveola_outbox_drift с check="authz_relation".
func driftTotal(t *testing.T, reader *sdkmetric.ManualReader) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	var total int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if m.Name != "alveola_outbox_drift" || !ok {
				continue
			}
			for _, dp := range sum.DataPoints {
				if v, _ := dp.Attributes.Value(attribute.Key("check")); v.AsString() == "authz_relation" {
					total += dp.Value
				}
			}
		}
	}
	return total
}
