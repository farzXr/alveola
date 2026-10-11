//go:build integration

package permify_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/testkit"
)

// fixtureRoles — источник ролей фикстуры с перечнем участников
// (authz.RoleLister) для обратного запроса встроенной реализации.
type fixtureRoles struct{ f matrixFixture }

func (r fixtureRoles) Roles(_ context.Context, tenant, user uuid.UUID) (authz.Roles, error) {
	if tenant != r.f.tenant {
		return authz.Roles{}, nil
	}
	return authz.Roles{Org: r.f.orgRoles[user], Sites: r.f.siteRoles[user]}, nil
}

func (r fixtureRoles) MemberRoles(_ context.Context, tenant uuid.UUID) (map[uuid.UUID]authz.Roles, error) {
	out := map[uuid.UUID]authz.Roles{}
	if tenant != r.f.tenant {
		return out, nil
	}
	for user, role := range r.f.orgRoles {
		out[user] = authz.Roles{Org: role, Sites: r.f.siteRoles[user]}
	}
	for user, sites := range r.f.siteRoles {
		out[user] = authz.Roles{Org: r.f.orgRoles[user], Sites: sites}
	}
	return out, nil
}

// locator — принадлежность площадок и устройств фикстуры.
type locator struct{ f matrixFixture }

func (l locator) Locate(_ context.Context, tenant uuid.UUID, r authz.Resource) (authz.Placement, bool, error) {
	id := uuid.MustParse(r.ID)
	if r.Type == authz.ResourceSite {
		return authz.Placement{SiteID: id}, tenant == l.f.tenant && (id == l.f.siteA || id == l.f.siteB), nil
	}
	if l.f.owners[id] != tenant {
		return authz.Placement{}, false, nil
	}
	return l.f.placement[id], true, nil
}

// Обратный запрос (R1.3.9; 10d/02): «у кого право view на площадку или
// устройство» — один ответ на обеих реализациях порта и та же матрица,
// что у Check: площадка A — владелец, наблюдатель организации и роли
// площадки A; нераспределённое устройство — только роли организации
// (FR-10a); устройство чужой организации — никто.
func TestSubjects_SameOnBothImplementations(t *testing.T) {
	t.Parallel()
	f := newMatrixFixture()
	l := locator{f}
	embedded := authz.NewEmbedded(fixtureRoles{f}, authz.Locators{Device: l, Site: l})
	engine, ok := f.permifyAuthorizer(t).(authz.SubjectLookup)
	require.True(t, ok, "реализация Permify — authz.SubjectLookup")
	impls := map[string]authz.SubjectLookup{"embedded": embedded, "permify": engine}
	for name, a := range impls {
		got, err := a.Subjects(t.Context(), f.tenant, authz.PermView, authz.Site(f.siteA))
		require.NoError(t, err, name)
		assert.ElementsMatch(t, []uuid.UUID{f.owner, f.viewer, f.adminA, f.viewerA, f.adminAvB}, got, name+": площадка A")
		got, err = a.Subjects(t.Context(), f.tenant, authz.PermView, authz.Device(f.devB))
		require.NoError(t, err, name)
		assert.ElementsMatch(t, []uuid.UUID{f.owner, f.viewer, f.adminAvB}, got, name+": устройство B")
		got, err = a.Subjects(t.Context(), f.tenant, authz.PermView, authz.Device(f.devFree))
		require.NoError(t, err, name)
		assert.ElementsMatch(t, []uuid.UUID{f.owner, f.viewer}, got, name+": нераспределённое — только роли организации")
		got, err = a.Subjects(t.Context(), f.tenant, authz.PermManage, authz.Device(f.devA))
		require.NoError(t, err, name)
		assert.ElementsMatch(t, []uuid.UUID{f.owner, f.adminA, f.adminAvB}, got, name+": manage устройства A")
		got, err = a.Subjects(t.Context(), f.tenant, authz.PermView, authz.Device(f.devForeign))
		require.NoError(t, err, name)
		assert.Empty(t, got, name+": устройство чужой организации")
	}
}

// Движок недоступен — обратный запрос отвечает apperr.Unavailable: отбор
// получателей переходит к деградации (R-7), а не к «никому».
func TestSubjects_EngineDownIsUnavailable(t *testing.T) {
	t.Parallel()
	p := testkit.Permify(t)
	p.URL = "http://127.0.0.1:1"
	a, err := permify.NewAuthorizer(p.Client(t), nil)
	require.NoError(t, err)
	_, err = a.Subjects(t.Context(), uuid.New(), authz.PermView, authz.Site(uuid.New()))
	assert.True(t, apperr.Is(err, apperr.Unavailable), "%v", err)
}
