//go:build integration

package testkit

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/authz/permify"
)

// У каждого вызова Permify свой арендатор со схемой: отношения одного
// теста не видны другому.
func TestPermify_TenantPerCall(t *testing.T) {
	t.Parallel()
	a, b := Permify(t), Permify(t)
	require.NotEqual(t, a.Tenant, b.Tenant)
	require.NotEmpty(t, a.SchemaVersion)

	owner := permify.Tuple{Entity: permify.Entity{Type: permify.TypeOrganization, ID: "o"}, Relation: permify.RelOwner,
		Subject: permify.Subject{Type: permify.TypeUser, ID: "u"}}
	_, err := a.Client(t).Write(t.Context(), []permify.Tuple{owner})
	require.NoError(t, err)

	for _, tc := range []struct {
		p    PermifyTenant
		want bool
	}{{a, true}, {b, false}} {
		ok, err := tc.p.Client(t).Check(t.Context(), owner.Entity, "view", owner.Subject)
		require.NoError(t, err)
		assert.Equal(t, tc.want, ok, tc.p.Tenant)
	}
}
