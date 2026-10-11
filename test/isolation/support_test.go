//go:build isolation

package isolation

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/api"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/testkit"
)

// Периметр консоли поддержки (T-71; FR-4, FR-32; R1.4.1): операции
// поперёк организаций доступны только сотруднику области alveola-platform
// с ролью platform:support и вторым фактором не старше 15 минут.
// Пользователь организации (токен клиентской области — в том числе
// владелец tenant-A), сотрудник без второго фактора и сотрудник без роли
// перечня не получают; клиентский слушатель консоль не обслуживает.
// Сотрудник видит обе организации фикстуры — это назначение консоли, а
// не утечка: данных участников в ответе нет.
func TestSupport_PerimeterOfConsole(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	a, b := s.tenants.A, s.tenants.B
	now := time.Now()
	sign := func(claims map[string]any) string {
		base := map[string]any{
			"iss": s.idp.Issuer(testkit.OIDCPlatformRealm), "sub": uuid.NewString(), "aud": testkit.OIDCPlatformID,
			"exp": now.Add(5 * time.Minute).Unix(), "auth_time": now.Unix(),
		}
		for k, v := range claims {
			base[k] = v
		}
		return s.idp.Sign(t, base)
	}
	const path = "/api/v1/support/organizations"

	refusals := map[string]struct {
		token  string
		status int
	}{
		"владелец tenant-A (клиентская область)": {s.idp.Token(t, a.UserIDs[0], a.ID), http.StatusUnauthorized},
		"без токена": {"", http.StatusUnauthorized},
		"сотрудник без второго фактора": {sign(map[string]any{"acr": "1", "amr": []string{"pwd"},
			"realm_access": map[string]any{"roles": []string{authn.PlatformSupport}}}), http.StatusUnauthorized},
		"сотрудник без роли": {sign(map[string]any{"acr": authn.ACRMFA}), http.StatusForbidden},
		"подтверждение старше 15 минут": {sign(map[string]any{"acr": authn.ACRMFA, "auth_time": now.Add(-16 * time.Minute).Unix(),
			"realm_access": map[string]any{"roles": []string{authn.PlatformSupport}}}), http.StatusUnauthorized},
	}
	for name, c := range refusals {
		r := s.staffCall(t, c.token, http.MethodGet, path, "")
		assert.Equal(t, c.status, r.status, "%s: %s", name, r.body)
		assert.NotContains(t, string(r.body), a.Name, name)
	}

	onClient := s.as(t, a.UserIDs[0], a.ID, http.MethodGet, path, "")
	assert.Equal(t, http.StatusNotFound, onClient.status, "клиентский слушатель консоль не обслуживает")

	r := s.staffCall(t, s.idp.StaffToken(t, uuid.NewString()), http.MethodGet, path, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var list api.SupportOrganizationList
	require.NoError(t, json.Unmarshal(r.body, &list))
	ids := map[string]bool{}
	for _, o := range list.Items {
		ids[o.Id] = true
	}
	assert.True(t, ids[a.ID.String()] && ids[b.ID.String()], "сотрудник видит организации обеих сторон")
	assert.NotContains(t, string(r.body), "@example", "адресов участников в перечне нет")
}
