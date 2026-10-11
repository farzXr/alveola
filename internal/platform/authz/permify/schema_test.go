package permify

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Схема в бинаре — дословно блок раздела 1 authorization-model.md:
// схема отношений — это код, описанный на уровне 4, и расхождение копии с
// документом означало бы, что движок исполняет не ту модель прав, которую
// проверяют ревью и матрица раздела 5.
func TestSchema_MatchesAuthorizationModel(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "diagrams", "11-c4-code", "00-cross-cutting", "authorization-model.md"))
	require.NoError(t, err)
	m := regexp.MustCompile("(?s)```perm\n(.*?)```").FindSubmatch(doc)
	require.NotNil(t, m, "в authorization-model.md нет блока ```perm")
	assert.Equal(t, string(m[1]), Schema, "internal/platform/authz/permify/schema.perm расходится с authorization-model.md, раздел 1")
}

// Таблицы отношений и прав пакета повторяют схему: каждое отношение и
// право из таблиц объявлено в schema.perm.
func TestSchema_TablesDeclared(t *testing.T) {
	t.Parallel()
	for entity, rels := range relations {
		for rel, subject := range rels {
			re := regexp.MustCompile(`(?s)entity ` + entity + ` \{.*?relation ` + rel + `\s+@` + subject)
			assert.Regexp(t, re, Schema, "%s#%s@%s", entity, rel, subject)
		}
	}
	for entity, perms := range permissions {
		for _, p := range perms {
			re := regexp.MustCompile(`(?s)entity ` + entity + ` \{.*?permission ` + p + `\s+=`)
			assert.Regexp(t, re, Schema, "%s.%s", entity, p)
		}
	}
}

func TestTuple_Validate(t *testing.T) {
	t.Parallel()
	ok := []Tuple{
		{Entity{TypeOrganization, "o"}, RelOwner, Subject{Type: TypeUser, ID: "u"}},
		{Entity{TypeSite, "s"}, RelOrganization, Subject{Type: TypeOrganization, ID: "o"}},
		{Entity{TypeSite, "s"}, RelViewer, Subject{Type: TypeUser, ID: "u"}},
		{Entity{TypeDevice, "d"}, RelSite, Subject{Type: TypeSite, ID: "s"}},
	}
	for _, tu := range ok {
		assert.NoError(t, tu.Validate(), tu.String())
	}
	bad := []Tuple{
		{Entity{"rule", "r"}, RelOrganization, Subject{Type: TypeOrganization, ID: "o"}},           // нет сущности rule
		{Entity{TypeSite, "s"}, RelOwner, Subject{Type: TypeUser, ID: "u"}},                        // Owner на площадке (FR-60)
		{Entity{TypeOrganization, "o"}, RelOwner, Subject{Type: TypeOrganization, ID: "o"}},        // не тот субъект
		{Entity{TypeDevice, ""}, RelSite, Subject{Type: TypeSite, ID: "s"}},                        // пустой идентификатор
		{Entity{TypeOrganization, "o"}, RelAdmin, Subject{Type: TypeUser, ID: "u", Relation: "x"}}, // множество
	}
	for _, tu := range bad {
		assert.ErrorIs(t, tu.Validate(), ErrInvalidTuple, tu.String())
	}
}

func TestFilter_Validate(t *testing.T) {
	t.Parallel()
	assert.NoError(t, Filter{EntityType: TypeOrganization, EntityIDs: []string{"o"}, SubjectType: TypeUser, SubjectIDs: []string{"u"}}.Validate())
	assert.NoError(t, Filter{EntityType: TypeSite, EntityIDs: []string{"s"}}.Validate(), "все отношения площадки")
	assert.NoError(t, Filter{EntityType: TypeDevice, EntityIDs: []string{"d"}, Relation: RelSite}.Validate())

	for name, f := range map[string]Filter{
		"без идентификаторов удалил бы отношения всех": {EntityType: TypeSite, Relation: RelViewer},
		"без типа сущности":     {EntityIDs: []string{"x"}},
		"неизвестное отношение": {EntityType: TypeSite, EntityIDs: []string{"s"}, Relation: RelOwner},
		"субъект без типа":      {EntityType: TypeSite, SubjectIDs: []string{"u"}},
		"не тот тип субъекта":   {EntityType: TypeDevice, EntityIDs: []string{"d"}, Relation: RelSite, SubjectType: TypeUser},
		"пустой идентификатор":  {EntityType: TypeSite, EntityIDs: []string{""}},
	} {
		assert.True(t, errors.Is(f.Validate(), ErrInvalidTuple), name)
	}
}

func TestHasPermission(t *testing.T) {
	t.Parallel()
	assert.True(t, HasPermission(TypeDevice, "acknowledge"))
	assert.True(t, HasPermission(TypeOrganization, "manage_billing"))
	assert.False(t, HasPermission(TypeSite, "manage_billing"), "у площадки нет биллинга")
	assert.False(t, HasPermission("rule", "view"))
}

// repoRoot — каталог с go.mod выше каталога пакета.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "go.mod не найден")
		dir = parent
	}
}
