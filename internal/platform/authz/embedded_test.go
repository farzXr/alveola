package authz_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/mocks"
)

// world — организация с двумя площадками и устройствами для матриц.
type world struct {
	tenant, foreign     uuid.UUID
	siteA, siteB        uuid.UUID
	devA, devB, devFree uuid.UUID
	devForeign          uuid.UUID
	user                uuid.UUID
	subject             authz.Subject
	roles               *mocks.RoleSource
	devices, sites      *mocks.ResourceLocator
	authorizer          *authz.Embedded
}

func newWorld(t *testing.T, roles authz.Roles) *world {
	t.Helper()
	w := &world{
		tenant: uuid.New(), foreign: uuid.New(),
		siteA: uuid.New(), siteB: uuid.New(),
		devA: uuid.New(), devB: uuid.New(), devFree: uuid.New(), devForeign: uuid.New(),
		user: uuid.New(),
	}
	w.subject = authz.Subject{TenantID: w.tenant, UserID: w.user}

	w.roles = mocks.NewRoleSource(t)
	w.roles.EXPECT().Roles(mock.Anything, w.tenant, w.user).Return(roles, nil).Maybe()

	// Устройства организации: на площадке A, на площадке B,
	// нераспределённое; устройство чужой организации в ней не находится.
	w.devices = mocks.NewResourceLocator(t)
	for dev, site := range map[uuid.UUID]uuid.UUID{w.devA: w.siteA, w.devB: w.siteB, w.devFree: uuid.Nil} {
		w.devices.EXPECT().Locate(mock.Anything, w.tenant, authz.Device(dev)).
			Return(authz.Placement{SiteID: site}, true, nil).Maybe()
	}
	w.devices.EXPECT().Locate(mock.Anything, w.tenant, authz.Device(w.devForeign)).
		Return(authz.Placement{}, false, nil).Maybe()

	w.sites = mocks.NewResourceLocator(t)
	for _, site := range []uuid.UUID{w.siteA, w.siteB} {
		w.sites.EXPECT().Locate(mock.Anything, w.tenant, authz.Site(site)).
			Return(authz.Placement{SiteID: site}, true, nil).Maybe()
	}

	w.authorizer = authz.NewEmbedded(w.roles, authz.Locators{Site: w.sites, Device: w.devices})
	return w
}

var allPermissions = []authz.Permission{
	authz.PermView, authz.PermOperate, authz.PermAdminister, authz.PermAcknowledge,
	authz.PermManage, authz.PermManageBilling, authz.PermManageMembers, authz.PermManageSites,
}

// Результат задачи: матрица прав authorization-model.md для ролей уровня
// организации. Ожидаемые значения выписаны из схемы отношений (раздел 1)
// и не вычисляются тем же кодом: для каждого типа ресурса — какие роли
// имеют каждое право; права, которых у типа нет, не имеет никто
// (умолчание — отказ). Роль организации действует на все ресурсы,
// включая нераспределённые устройства.
func TestEmbedded_OrgRoleMatrix(t *testing.T) {
	t.Parallel()
	const (
		O = authz.OrgOwner
		A = authz.OrgAdmin
		P = authz.OrgOperator
		V = authz.OrgViewer
	)
	type cell = map[authz.Permission][]authz.OrgRole
	org := cell{
		authz.PermView:          {O, A, P, V},
		authz.PermOperate:       {O, A, P},
		authz.PermAdminister:    {O, A},
		authz.PermManageBilling: {O},    // подписка и оплата — только Owner (FR-9, US-209)
		authz.PermManageMembers: {O, A}, // Р-5: одно право administer
		authz.PermManageSites:   {O, A},
	}
	site := cell{
		authz.PermView:       {O, A, P, V},
		authz.PermOperate:    {O, A, P},
		authz.PermAdminister: {O, A},
	}
	device := cell{
		authz.PermView:        {O, A, P, V},
		authz.PermAcknowledge: {O, A, P}, // подтверждение тревоги (FR-20)
		authz.PermManage:      {O, A},    // привязка, отвязка, отзыв сертификата
	}

	for _, role := range []authz.OrgRole{O, A, P, V} {
		w := newWorld(t, authz.Roles{Org: role})
		resources := []struct {
			name string
			r    authz.Resource
			want cell
		}{
			{"организация", authz.Organization(w.tenant), org},
			{"площадка A", authz.Site(w.siteA), site},
			{"устройство на площадке A", authz.Device(w.devA), device},
			{"нераспределённое устройство", authz.Device(w.devFree), device},
		}
		for _, res := range resources {
			for _, p := range allPermissions {
				got, err := w.authorizer.Check(t.Context(), w.subject, p, res.r)
				require.NoError(t, err)
				want := false
				for _, allowed := range res.want[p] {
					want = want || allowed == role
				}
				assert.Equal(t, want, got, "%s: %s.%s", role, res.name, p)
			}
		}
	}
}

// Без ролей (не участник организации) — отказ во всём.
func TestEmbedded_NoRolesDeniesEverything(t *testing.T) {
	t.Parallel()
	w := newWorld(t, authz.Roles{})
	for _, r := range []authz.Resource{authz.Organization(w.tenant), authz.Site(w.siteA), authz.Device(w.devA), authz.Device(w.devFree)} {
		for _, p := range allPermissions {
			got, err := w.authorizer.Check(t.Context(), w.subject, p, r)
			require.NoError(t, err)
			assert.False(t, got, "%s.%s", r.Type, p)
		}
	}
}

// Матрица authorization-model.md, раздел 5: субъект × устройство →
// ожидаемый исход API. Именно здесь ошибка реализации даёт утечку: 403
// вместо 404 подтверждает существование ресурса (FR-51).
func TestEmbedded_AuthorizationModelMatrix(t *testing.T) {
	t.Parallel()
	const (
		full     = "полный доступ"
		readOnly = "чтение; изменение → 403"
		notFound = "404"
	)
	type row struct {
		subject string
		roles   func(w *world) authz.Roles
		// исходы для устройства на A, на B, нераспределённого, чужого
		want [4]string
	}
	rows := []row{
		{"organization#owner", func(*world) authz.Roles { return authz.Roles{Org: authz.OrgOwner} },
			[4]string{full, full, full, notFound}},
		{"organization#viewer", func(*world) authz.Roles { return authz.Roles{Org: authz.OrgViewer} },
			[4]string{readOnly, readOnly, readOnly, notFound}},
		{"site:A#admin", func(w *world) authz.Roles {
			return authz.Roles{Sites: map[uuid.UUID]authz.SiteRole{w.siteA: authz.SiteAdmin}}
		}, [4]string{full, notFound, notFound, notFound}},
		{"site:A#viewer", func(w *world) authz.Roles {
			return authz.Roles{Sites: map[uuid.UUID]authz.SiteRole{w.siteA: authz.SiteViewer}}
		}, [4]string{readOnly, notFound, notFound, notFound}},
		{"site:A#admin + site:B#viewer", func(w *world) authz.Roles {
			return authz.Roles{Sites: map[uuid.UUID]authz.SiteRole{w.siteA: authz.SiteAdmin, w.siteB: authz.SiteViewer}}
		}, [4]string{full, readOnly, notFound, notFound}},
		{"без отношений", func(*world) authz.Roles { return authz.Roles{} },
			[4]string{notFound, notFound, notFound, notFound}},
	}

	for _, rw := range rows {
		t.Run(rw.subject, func(t *testing.T) {
			t.Parallel()
			// Роли зависят от идентификаторов площадок мира: сначала мир,
			// затем мок источника ролей с ними.
			probe := newWorld(t, authz.Roles{})
			roles := mocks.NewRoleSource(t)
			roles.EXPECT().Roles(mock.Anything, probe.tenant, probe.user).Return(rw.roles(probe), nil).Maybe()
			a := authz.NewEmbedded(roles, authz.Locators{Site: probe.sites, Device: probe.devices})

			for i, dev := range []uuid.UUID{probe.devA, probe.devB, probe.devFree, probe.devForeign} {
				read := authz.Require(t.Context(), a, probe.subject, authz.PermView, authz.Device(dev))
				modify := authz.Require(t.Context(), a, probe.subject, authz.PermManage, authz.Device(dev))
				var got string
				switch {
				case read == nil && modify == nil:
					got = full
				case read == nil && apperr.Is(modify, apperr.Forbidden):
					got = readOnly
				case apperr.Is(read, apperr.NotFound) && apperr.Is(modify, apperr.NotFound):
					got = notFound
				default:
					got = "чтение: " + apperr.KindOf(read).String() + ", изменение: " + apperr.KindOf(modify).String()
				}
				assert.Equal(t, rw.want[i], got, "устройство %d (A, B, нераспределённое, чужое)", i)
			}
		})
	}
}

// Ресурс чужой организации: отказ и 404, источник ролей не опрашивается.
func TestEmbedded_ForeignOrganization(t *testing.T) {
	t.Parallel()
	roles := mocks.NewRoleSource(t) // без ожиданий: вызов — провал теста
	a := authz.NewEmbedded(roles, authz.Locators{})
	s := authz.Subject{TenantID: uuid.New(), UserID: uuid.New()}

	ok, err := a.Check(t.Context(), s, authz.PermView, authz.Organization(uuid.New()))
	require.NoError(t, err)
	assert.False(t, ok)
	err = authz.Require(t.Context(), a, s, authz.PermAdminister, authz.Organization(uuid.New()))
	assert.True(t, apperr.Is(err, apperr.NotFound))
}

// Недоступный источник ролей или принадлежности — ошибка вида
// Unavailable (503 с Retry-After), а не отказ 403 и не 404
// (authorization-model.md, раздел 6).
func TestEmbedded_SourceUnavailable(t *testing.T) {
	t.Parallel()
	tenant, user := uuid.New(), uuid.New()
	s := authz.Subject{TenantID: tenant, UserID: user}
	down := errors.New("connection refused")

	roles := mocks.NewRoleSource(t)
	roles.EXPECT().Roles(mock.Anything, tenant, user).Return(authz.Roles{}, down).Maybe()
	a := authz.NewEmbedded(roles, authz.Locators{})
	_, err := a.Check(t.Context(), s, authz.PermView, authz.Organization(tenant))
	assert.True(t, apperr.Is(err, apperr.Unavailable), "источник ролей: %v", err)
	assert.ErrorIs(t, err, down)
	err = authz.Require(t.Context(), a, s, authz.PermManage, authz.Device(uuid.New()))
	assert.True(t, apperr.Is(err, apperr.Unavailable), "Require не маскирует отказ под 403/404")
	_, err = a.AccessibleSites(t.Context(), s, authz.PermView)
	assert.True(t, apperr.Is(err, apperr.Unavailable))

	okRoles := mocks.NewRoleSource(t)
	okRoles.EXPECT().Roles(mock.Anything, tenant, user).Return(authz.Roles{Org: authz.OrgOwner}, nil)
	devices := mocks.NewResourceLocator(t)
	devices.EXPECT().Locate(mock.Anything, tenant, mock.Anything).Return(authz.Placement{}, false, down)
	a = authz.NewEmbedded(okRoles, authz.Locators{Device: devices})
	_, err = a.Check(t.Context(), s, authz.PermView, authz.Device(uuid.New()))
	assert.True(t, apperr.Is(err, apperr.Unavailable), "источник принадлежности: %v", err)
}

// Тип ресурса без подключённого источника принадлежности — дефект
// сборки, а не молчаливый отказ.
func TestEmbedded_MissingLocator(t *testing.T) {
	t.Parallel()
	tenant, user := uuid.New(), uuid.New()
	roles := mocks.NewRoleSource(t)
	roles.EXPECT().Roles(mock.Anything, tenant, user).Return(authz.Roles{Org: authz.OrgOwner}, nil)
	a := authz.NewEmbedded(roles, authz.Locators{})
	_, err := a.Check(t.Context(), authz.Subject{TenantID: tenant, UserID: user}, authz.PermView, authz.Site(uuid.New()))
	assert.ErrorIs(t, err, authz.ErrNoLocator)
}

// Перечень площадок для list-эндпоинтов: роль организации — вся
// организация; роли площадок — только площадки, где право есть.
func TestEmbedded_AccessibleSites(t *testing.T) {
	t.Parallel()
	siteA, siteB := uuid.New(), uuid.New()
	cases := []struct {
		name  string
		roles authz.Roles
		p     authz.Permission
		want  authz.SiteScope
	}{
		{"owner", authz.Roles{Org: authz.OrgOwner}, authz.PermManage, authz.SiteScope{OrgWide: true}},
		{"viewer организации, просмотр", authz.Roles{Org: authz.OrgViewer}, authz.PermView, authz.SiteScope{OrgWide: true}},
		{"viewer организации + admin площадки A, изменение", authz.Roles{Org: authz.OrgViewer,
			Sites: map[uuid.UUID]authz.SiteRole{siteA: authz.SiteAdmin}}, authz.PermManage, authz.SiteScope{SiteIDs: []uuid.UUID{siteA}}},
		{"admin A + viewer B, просмотр", authz.Roles{Sites: map[uuid.UUID]authz.SiteRole{siteA: authz.SiteAdmin, siteB: authz.SiteViewer}},
			authz.PermView, authz.SiteScope{SiteIDs: sorted(siteA, siteB)}},
		{"admin A + viewer B, подтверждение тревог", authz.Roles{Sites: map[uuid.UUID]authz.SiteRole{siteA: authz.SiteAdmin, siteB: authz.SiteViewer}},
			authz.PermAcknowledge, authz.SiteScope{SiteIDs: []uuid.UUID{siteA}}},
		{"без ролей", authz.Roles{}, authz.PermView, authz.SiteScope{SiteIDs: []uuid.UUID{}}},
		{"право не площадки", authz.Roles{Org: authz.OrgOwner}, authz.PermManageBilling, authz.SiteScope{}},
	}
	for _, tc := range cases {
		tenant, user := uuid.New(), uuid.New()
		roles := mocks.NewRoleSource(t)
		roles.EXPECT().Roles(mock.Anything, tenant, user).Return(tc.roles, nil).Maybe()
		a := authz.NewEmbedded(roles, authz.Locators{})
		got, err := a.AccessibleSites(context.Background(), authz.Subject{TenantID: tenant, UserID: user}, tc.p)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got, tc.name)
	}
}

// Субъект без организации или пользователя — отказ без запросов.
func TestEmbedded_EmptySubjectDenied(t *testing.T) {
	t.Parallel()
	a := authz.NewEmbedded(mocks.NewRoleSource(t), authz.Locators{})
	ok, err := a.Check(t.Context(), authz.Subject{}, authz.PermView, authz.Organization(uuid.Nil))
	require.NoError(t, err)
	assert.False(t, ok)
	scope, err := a.AccessibleSites(t.Context(), authz.Subject{TenantID: uuid.New()}, authz.PermView)
	require.NoError(t, err)
	assert.Equal(t, authz.SiteScope{}, scope)
}

// sorted — идентификаторы в порядке байтов, как их возвращает
// AccessibleSites.
func sorted(ids ...uuid.UUID) []uuid.UUID {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return out
}
