//go:build integration

package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/testkit"
)

// alveola migrate permify записывает схему отношений в арендатора
// permify.tenant и печатает её версию; после записи движок отвечает на
// проверки по ней (R1.3.1). Повтор — новая версия, без ошибки.
func TestRun_MigratePermify(t *testing.T) {
	p := testkit.Permify(t)
	t.Setenv("ALVEOLA_PG__DSN", "postgres://alveola@localhost/alveola")
	t.Setenv("ALVEOLA_PERMIFY__URL", p.URL)
	t.Setenv("ALVEOLA_PERMIFY__TOKEN", p.Token)
	t.Setenv("ALVEOLA_PERMIFY__TENANT", p.Tenant)

	var out strings.Builder
	require.NoError(t, run(t.Context(), []string{"migrate", "permify"}, &out))
	assert.Contains(t, out.String(), "permify: арендатор "+p.Tenant+", версия схемы ")
	first := out.String()
	out.Reset()
	require.NoError(t, run(t.Context(), []string{"migrate", "permify"}, &out))
	assert.NotEqual(t, first, out.String(), "каждая запись — новая версия")

	c := p.Client(t)
	_, err := c.Write(t.Context(), []permify.Tuple{{
		Entity: permify.Entity{Type: permify.TypeOrganization, ID: "o"}, Relation: permify.RelOwner,
		Subject: permify.Subject{Type: permify.TypeUser, ID: "u"},
	}})
	require.NoError(t, err)
	ok, err := c.Check(t.Context(), permify.Entity{Type: permify.TypeOrganization, ID: "o"}, "manage_billing",
		permify.Subject{Type: permify.TypeUser, ID: "u"})
	require.NoError(t, err)
	assert.True(t, ok)

	t.Setenv("ALVEOLA_PERMIFY__TOKEN", "wrong")
	require.Error(t, run(t.Context(), []string{"migrate", "permify"}, &out), "неверный ключ — отказ")
}
