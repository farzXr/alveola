//go:build integration

package schemareg_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/schemareg"
	"alveola/internal/platform/testkit"
)

// Apicurio Registry с правилами кластера: схемы каталога регистрируются,
// повтор новой версии не создаёт, поиск без регистрации возвращает тот же
// идентификатор, текст читается по идентификатору.
func TestApicurio_CatalogAndLookup(t *testing.T) {
	t.Parallel()
	reg := testkit.Apicurio(t)
	c := reg.Client(t)
	ctx := t.Context()

	mode, err := c.Compatibility(ctx)
	require.NoError(t, err)
	assert.Equal(t, schemareg.FullTransitive, mode)

	reg.RegisterCatalog(t)
	reg.RegisterCatalog(t)

	subject := "t." + uuid.NewString() + "-value"
	const v1 = `{"type":"record","name":"T","namespace":"t","fields":[{"name":"a","type":"string"}]}`
	id, err := c.Register(ctx, subject, v1)
	require.NoError(t, err)
	again, err := c.Register(ctx, subject, v1)
	require.NoError(t, err)
	assert.Equal(t, id, again, "повтор той же схемы")
	found, err := c.Lookup(ctx, subject, v1)
	require.NoError(t, err)
	assert.Equal(t, id, found)
	text, err := c.SchemaByID(ctx, id)
	require.NoError(t, err)
	assert.JSONEq(t, v1, text)

	_, err = c.Lookup(ctx, subject, `{"type":"record","name":"T","namespace":"t","fields":[]}`)
	require.ErrorIs(t, err, schemareg.ErrNotFound)
	_, err = c.SchemaByID(ctx, 1<<30)
	require.ErrorIs(t, err, schemareg.ErrNotFound)
}

// FULL_TRANSITIVE (06-data-contracts.md, раздел 6.1): v3 совместима с
// последней версией v2 (у поля a в v2 есть умолчание), но не с v1, у
// которой умолчания нет, — реестр в режиме BACKWARD или FULL принял бы её.
// Смена типа поля отвергается всегда.
func TestApicurio_FullTransitiveRejects(t *testing.T) {
	t.Parallel()
	c := testkit.Apicurio(t).Client(t)
	ctx := t.Context()
	subject := "t." + uuid.NewString() + "-value"
	_, err := c.Register(ctx, subject, `{"type":"record","name":"T","namespace":"t","fields":[{"name":"a","type":"string"}]}`)
	require.NoError(t, err)
	_, err = c.Register(ctx, subject, `{"type":"record","name":"T","namespace":"t","fields":[{"name":"a","type":"string","default":"x"}]}`)
	require.NoError(t, err)

	_, err = c.Register(ctx, subject, `{"type":"record","name":"T","namespace":"t","fields":[]}`)
	require.ErrorIs(t, err, schemareg.ErrIncompatible, "удаление поля без умолчания в v1")
	_, err = c.Register(ctx, subject, `{"type":"record","name":"T","namespace":"t","fields":[{"name":"a","type":"int","default":1}]}`)
	require.ErrorIs(t, err, schemareg.ErrIncompatible, "смена типа")
	_, err = c.Register(ctx, subject, `{"type":"record","name":"T","namespace":"t","fields":[`+
		`{"name":"a","type":"string","default":"x"},{"name":"b","type":["null","string"],"default":null}]}`)
	require.NoError(t, err, "добавление поля с умолчанием")
}
