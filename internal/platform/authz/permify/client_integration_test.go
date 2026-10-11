//go:build integration

package permify_test

import (
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/testkit"
)

func tuple(et, eid, rel, st, sid string) permify.Tuple {
	return permify.Tuple{Entity: permify.Entity{Type: et, ID: eid}, Relation: rel, Subject: permify.Subject{Type: st, ID: sid}}
}

func user(id string) permify.Subject { return permify.Subject{Type: permify.TypeUser, ID: id} }

// Схема загружена, проверки отвечают (результат R1.3.1): движок исполняет
// schema.perm — права площадки объединяются с правами организации,
// нераспределённое устройство закрыто ролям площадки, Owner на площадке
// схемой не выражается.
func TestClient_SchemaAnswersChecks(t *testing.T) {
	t.Parallel()
	p := testkit.Permify(t)
	require.NotEmpty(t, p.SchemaVersion)
	c := p.Client(t)
	ctx := t.Context()

	_, err := c.Write(ctx, []permify.Tuple{
		tuple("organization", "o1", "owner", "user", "owner"),
		tuple("organization", "o1", "viewer", "user", "viewer"),
		tuple("site", "s1", "organization", "organization", "o1"),
		tuple("site", "s2", "organization", "organization", "o1"),
		tuple("site", "s1", "admin", "user", "siteadmin"),
		tuple("device", "d1", "organization", "organization", "o1"),
		tuple("device", "d1", "site", "site", "s1"),
		tuple("device", "d2", "organization", "organization", "o1"),
		tuple("device", "d2", "site", "site", "s2"),
		tuple("device", "free", "organization", "organization", "o1"),
	})
	require.NoError(t, err)

	cases := []struct {
		user, entity, id, perm string
		want                   bool
	}{
		{"owner", "organization", "o1", "manage_billing", true},
		{"viewer", "organization", "o1", "view", true},
		{"viewer", "organization", "o1", "administer", false},
		{"viewer", "device", "d1", "view", true},
		{"viewer", "device", "d1", "manage", false},
		{"siteadmin", "device", "d1", "manage", true},
		{"siteadmin", "device", "d2", "view", false},   // чужая площадка
		{"siteadmin", "device", "free", "view", false}, // нераспределённое (FR-10a)
		{"siteadmin", "organization", "o1", "view", false},
		{"owner", "device", "free", "manage", true},
		{"stranger", "device", "d1", "view", false},
	}
	for _, tc := range cases {
		got, err := c.Check(ctx, permify.Entity{Type: tc.entity, ID: tc.id}, tc.perm, user(tc.user))
		require.NoError(t, err)
		assert.Equal(t, tc.want, got, "%s → %s:%s.%s", tc.user, tc.entity, tc.id, tc.perm)
	}

	sites, err := c.LookupEntity(ctx, permify.TypeSite, "view", user("siteadmin"))
	require.NoError(t, err)
	assert.Equal(t, []string{"s1"}, sites)
	sites, err = c.LookupEntity(ctx, permify.TypeSite, "view", user("viewer"))
	require.NoError(t, err)
	sort.Strings(sites)
	assert.Equal(t, []string{"s1", "s2"}, sites, "роль организации видит все площадки")
}

// Запись идемпотентна, удаление — по фильтру, чтение — все страницы.
func TestClient_WriteDeleteRead(t *testing.T) {
	t.Parallel()
	c := testkit.Permify(t).Client(t)
	ctx := t.Context()

	owner := tuple("organization", "o1", "owner", "user", "u1")
	_, err := c.Write(ctx, []permify.Tuple{owner, tuple("organization", "o1", "admin", "user", "u2")})
	require.NoError(t, err)
	_, err = c.Write(ctx, []permify.Tuple{owner})
	require.NoError(t, err, "повтор записи кортежа — не ошибка")

	got, err := c.Read(ctx, permify.Filter{EntityType: permify.TypeOrganization})
	require.NoError(t, err)
	assert.Len(t, got, 2, "повтор не создал второго кортежа")

	// Все отношения пользователя u2 в организации — фильтром без отношения.
	_, err = c.Delete(ctx, permify.Filter{EntityType: permify.TypeOrganization, EntityIDs: []string{"o1"},
		SubjectType: permify.TypeUser, SubjectIDs: []string{"u2"}})
	require.NoError(t, err)
	_, err = c.Delete(ctx, permify.Filter{EntityType: permify.TypeOrganization, EntityIDs: []string{"o1"},
		SubjectType: permify.TypeUser, SubjectIDs: []string{"nobody"}})
	require.NoError(t, err, "удаление несуществующего — не ошибка")

	got, err = c.Read(ctx, permify.Filter{EntityType: permify.TypeOrganization, EntityIDs: []string{"o1"}})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, owner.String(), got[0].String())
}

// Арендатор без схемы — ошибка API, а не «нет доступа».
func TestClient_UnknownTenant(t *testing.T) {
	t.Parallel()
	p := testkit.Permify(t)
	p.Tenant = "no-such-tenant"
	_, err := p.Client(t).Check(t.Context(), permify.Entity{Type: "device", ID: "d"}, "view", user("u"))
	var apiErr *permify.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, 404, apiErr.Status)
}
