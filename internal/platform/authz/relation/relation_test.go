package relation

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/authz"
)

func TestKeys(t *testing.T) {
	t.Parallel()
	tenant := uuid.MustParse("00000000-0000-7000-8000-000000000001")
	user := uuid.MustParse("00000000-0000-7000-8000-000000000002")
	assert.Equal(t, "organization:00000000-0000-7000-8000-000000000001#role@user:00000000-0000-7000-8000-000000000002",
		OrgRoleKey(tenant, user))
	assert.Equal(t, "device:00000000-0000-7000-8000-000000000002#organization", DeviceOrganizationKey(user))
	assert.Equal(t, "device:00000000-0000-7000-8000-000000000002#site", DeviceSiteKey(user))
	assert.Equal(t, "owner", OrgRelation(authz.OrgOwner))
	assert.Equal(t, "viewer", OrgRelation(authz.OrgViewer))
}

// Тело записи — устойчивый JSON: его читает публикатор другой версии
// (выкат) и сверщик.
func TestChange_JSON(t *testing.T) {
	t.Parallel()
	c := Change{
		Delete: &Filter{EntityType: "organization", EntityIDs: []string{"T"}, SubjectType: "user", SubjectIDs: []string{"U"}},
		Write:  &Tuple{Entity: Entity{"organization", "T"}, Relation: "admin", Subject: Subject{"user", "U"}},
	}
	b, err := json.Marshal(c)
	require.NoError(t, err)
	assert.JSONEq(t, `{"delete":{"entity_type":"organization","entity_ids":["T"],"subject_type":"user","subject_ids":["U"]},
		"write":{"entity":{"type":"organization","id":"T"},"relation":"admin","subject":{"type":"user","id":"U"}}}`, string(b))
	got, err := Decode(b)
	require.NoError(t, err)
	assert.Equal(t, c, got)
	assert.Equal(t, "organization:T#admin@user:U", got.Write.String())
}

func TestChange_Validate(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]Change{
		"пустое": {},
		"фильтр без идентификаторов": {Delete: &Filter{EntityType: "site", Relation: "viewer"}},
		"фильтр без типа":            {Delete: &Filter{EntityIDs: []string{"s"}}},
		"кортеж без субъекта":        {Write: &Tuple{Entity: Entity{"device", "d"}, Relation: "site"}},
		"кортеж без отношения":       {Write: &Tuple{Entity: Entity{"device", "d"}, Subject: Subject{"site", "s"}}},
	} {
		assert.Error(t, c.Validate(), name)
	}
	_, err := Decode([]byte(`{"write":`))
	assert.Error(t, err, "неразбираемое тело")
	_, err = Decode([]byte(`{}`))
	assert.ErrorIs(t, err, ErrEmptyChange)
}
