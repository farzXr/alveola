//go:build integration

package permify_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	authzmocks "alveola/internal/platform/authz/mocks"
	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/testkit"
)

// matrixFixture — участники матрицы authorization-model.md, раздел 5:
// организация T с площадками A и B, устройства на A, на B,
// нераспределённое и устройство чужой организации.
type matrixFixture struct {
	tenant, foreign                          uuid.UUID
	siteA, siteB                             uuid.UUID
	devA, devB, devFree, devForeign          uuid.UUID
	owner, viewer, adminA, viewerA, adminAvB uuid.UUID
	stranger                                 uuid.UUID
	orgRoles                                 map[uuid.UUID]authz.OrgRole
	siteRoles                                map[uuid.UUID]map[uuid.UUID]authz.SiteRole
	placement                                map[uuid.UUID]authz.Placement // устройство → площадка
	owners                                   map[uuid.UUID]uuid.UUID       // устройство → организация
}

func newMatrixFixture() matrixFixture {
	n := func() uuid.UUID { return uuid.New() }
	f := matrixFixture{tenant: n(), foreign: n(), siteA: n(), siteB: n(), devA: n(), devB: n(), devFree: n(), devForeign: n(),
		owner: n(), viewer: n(), adminA: n(), viewerA: n(), adminAvB: n(), stranger: n()}
	f.orgRoles = map[uuid.UUID]authz.OrgRole{f.owner: authz.OrgOwner, f.viewer: authz.OrgViewer}
	f.siteRoles = map[uuid.UUID]map[uuid.UUID]authz.SiteRole{
		f.adminA:   {f.siteA: authz.SiteAdmin},
		f.viewerA:  {f.siteA: authz.SiteViewer},
		f.adminAvB: {f.siteA: authz.SiteAdmin, f.siteB: authz.SiteViewer},
	}
	f.placement = map[uuid.UUID]authz.Placement{f.devA: {SiteID: f.siteA}, f.devB: {SiteID: f.siteB}, f.devFree: {}}
	f.owners = map[uuid.UUID]uuid.UUID{f.devA: f.tenant, f.devB: f.tenant, f.devFree: f.tenant, f.devForeign: f.foreign}
	return f
}

// embedded — встроенная реализация над источниками ролей и
// принадлежности фикстуры.
func (f matrixFixture) embedded(t *testing.T) authz.Authorizer {
	t.Helper()
	roles := authzmocks.NewRoleSource(t)
	roles.EXPECT().Roles(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, tenant, user uuid.UUID) (authz.Roles, error) {
			if tenant != f.tenant {
				return authz.Roles{}, nil
			}
			return authz.Roles{Org: f.orgRoles[user], Sites: f.siteRoles[user]}, nil
		}).Maybe()
	devices := authzmocks.NewResourceLocator(t)
	devices.EXPECT().Locate(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, tenant uuid.UUID, r authz.Resource) (authz.Placement, bool, error) {
			id := uuid.MustParse(r.ID)
			if f.owners[id] != tenant {
				return authz.Placement{}, false, nil
			}
			return f.placement[id], true, nil
		}).Maybe()
	return authz.NewEmbedded(roles, authz.Locators{Device: devices})
}

// permifyAuthorizer — Permify с отношениями фикстуры, записанными так, как
// их пишут публикаторы (R1.3.2).
func (f matrixFixture) permifyAuthorizer(t *testing.T) authz.Authorizer {
	t.Helper()
	c := testkit.Permify(t).Client(t)
	var tuples []permify.Tuple
	add := func(et string, eid uuid.UUID, rel, st string, sid uuid.UUID) {
		tuples = append(tuples, permify.Tuple{Entity: permify.Entity{Type: et, ID: eid.String()}, Relation: rel,
			Subject: permify.Subject{Type: st, ID: sid.String()}})
	}
	for user, role := range f.orgRoles {
		add(permify.TypeOrganization, f.tenant, strings.ToLower(string(role)), permify.TypeUser, user)
	}
	for _, site := range []uuid.UUID{f.siteA, f.siteB} {
		add(permify.TypeSite, site, permify.RelOrganization, permify.TypeOrganization, f.tenant)
	}
	for user, sites := range f.siteRoles {
		for site, role := range sites {
			add(permify.TypeSite, site, strings.ToLower(string(role)), permify.TypeUser, user)
		}
	}
	for dev, org := range f.owners {
		add(permify.TypeDevice, dev, permify.RelOrganization, permify.TypeOrganization, org)
		if p := f.placement[dev]; p.SiteID != uuid.Nil {
			add(permify.TypeDevice, dev, permify.RelSite, permify.TypeSite, p.SiteID)
		}
	}
	_, err := c.Write(t.Context(), tuples)
	require.NoError(t, err)
	a, err := permify.NewAuthorizer(c, nil)
	require.NoError(t, err)
	return a
}

// Исход ячейки матрицы для чтения и изменения устройства.
type cell int

const (
	full     cell = iota // чтение и изменение
	readOnly             // чтение; изменение → 403
	hidden               // 404 и на чтение, и на изменение
)

// Матрица authorization-model.md, раздел 5, на ОБЕИХ реализациях порта
// (R1.3.3, R-13): замена встроенной реализации движком не меняет ни одного
// ответа, которые видит клиент (authz.Require: nil, 403, 404).
func TestMatrix_SameOnBothImplementations(t *testing.T) {
	t.Parallel()
	f := newMatrixFixture()
	impls := map[string]authz.Authorizer{"embedded": f.embedded(t), "permify": f.permifyAuthorizer(t)}
	devices := []uuid.UUID{f.devA, f.devB, f.devFree, f.devForeign}
	matrix := []struct {
		name  string
		user  uuid.UUID
		cells [4]cell // A, B, нераспределённое, чужой организации
	}{
		{"organization#owner", f.owner, [4]cell{full, full, full, hidden}},
		{"organization#viewer", f.viewer, [4]cell{readOnly, readOnly, readOnly, hidden}},
		{"site:A#admin", f.adminA, [4]cell{full, hidden, hidden, hidden}},
		{"site:A#viewer", f.viewerA, [4]cell{readOnly, hidden, hidden, hidden}},
		{"site:A#admin + site:B#viewer", f.adminAvB, [4]cell{full, readOnly, hidden, hidden}},
		{"без отношений", f.stranger, [4]cell{hidden, hidden, hidden, hidden}},
	}
	for name, a := range impls {
		for _, row := range matrix {
			s := authz.Subject{TenantID: f.tenant, UserID: row.user}
			for i, dev := range devices {
				view := authz.Require(t.Context(), a, s, authz.PermView, authz.Device(dev))
				manage := authz.Require(t.Context(), a, s, authz.PermManage, authz.Device(dev))
				where := name + " " + row.name + " устройство " + [4]string{"A", "B", "нераспределённое", "чужое"}[i]
				switch row.cells[i] {
				case full:
					assert.NoError(t, view, where)
					assert.NoError(t, manage, where)
				case readOnly:
					assert.NoError(t, view, where)
					assert.True(t, apperr.Is(manage, apperr.Forbidden), "%s: изменение → 403, а не %v", where, manage)
				case hidden:
					assert.True(t, apperr.Is(view, apperr.NotFound), "%s: чтение → 404, а не %v", where, view)
					assert.True(t, apperr.Is(manage, apperr.NotFound), "%s: изменение → 404, а не %v", where, manage)
				}
			}
		}
		// Область действия list-эндпоинтов: та же на обеих реализациях.
		scope, err := a.AccessibleSites(t.Context(), authz.Subject{TenantID: f.tenant, UserID: f.adminAvB}, authz.PermView)
		require.NoError(t, err, name)
		assert.False(t, scope.OrgWide, name)
		assert.ElementsMatch(t, []uuid.UUID{f.siteA, f.siteB}, scope.SiteIDs, name)
		scope, err = a.AccessibleSites(t.Context(), authz.Subject{TenantID: f.tenant, UserID: f.adminAvB}, authz.PermManage)
		require.NoError(t, err, name)
		assert.Equal(t, []uuid.UUID{f.siteA}, scope.SiteIDs, name+": manage = site.administer")
		scope, err = a.AccessibleSites(t.Context(), authz.Subject{TenantID: f.tenant, UserID: f.viewer}, authz.PermView)
		require.NoError(t, err, name)
		assert.True(t, scope.OrgWide, name)
		ok, err := a.Check(t.Context(), authz.Subject{TenantID: f.tenant, UserID: f.owner}, authz.PermManageBilling,
			authz.Organization(f.foreign))
		require.NoError(t, err, name)
		assert.False(t, ok, name+": чужая организация")
	}
}

// Fail-closed (R-7): движок недоступен — apperr.Unavailable (503), а не
// отказ в доступе; необъявленное право — отказ без обращения к движку.
func TestAuthorizer_EngineDownIsUnavailable(t *testing.T) {
	t.Parallel()
	p := testkit.Permify(t)
	p.URL = "http://127.0.0.1:1" // закрытый порт
	a, err := permify.NewAuthorizer(p.Client(t), nil)
	require.NoError(t, err)
	s := authz.Subject{TenantID: uuid.New(), UserID: uuid.New()}

	_, err = a.Check(t.Context(), s, authz.PermView, authz.Device(uuid.New()))
	assert.True(t, apperr.Is(err, apperr.Unavailable), "%v", err)
	err = authz.Require(t.Context(), a, s, authz.PermView, authz.Organization(s.TenantID))
	assert.True(t, apperr.Is(err, apperr.Unavailable), "Require не превращает отказ движка в 404: %v", err)
	_, err = a.AccessibleSites(t.Context(), s, authz.PermView)
	assert.True(t, apperr.Is(err, apperr.Unavailable), "%v", err)

	ok, err := a.Check(t.Context(), s, authz.PermManageBilling, authz.Device(uuid.New()))
	require.NoError(t, err, "у устройства нет права manage_billing — отказ без движка")
	assert.False(t, ok)
}
