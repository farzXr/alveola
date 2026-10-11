//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startApp — приложение с поставщиком идентичности testkit (setEnv):
// токены выпускает тест, Keycloak не нужен; остановка — по окончании
// теста.
func startApp(t *testing.T) (addrs, string) {
	t.Helper()
	a := setEnv(t)
	done := startRun(t, a)
	t.Cleanup(func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	})
	return a, "http://" + a.public
}

// createOrgWithToken — регистрация организации пользователем user (US-101)
// по токену без организации; возвращает идентификатор организации и
// токен владельца с ней.
func createOrgWithToken(t *testing.T, a addrs, base string, user uuid.UUID) (string, string) {
	t.Helper()
	status, body := bearer(t, http.MethodPost, base+"/api/v1/organizations", a.idp.Token(t, user, uuid.Nil),
		`{"name":"Гимназия № 1","ownerEmail":"`+user.String()+`@example.test"}`)
	require.Equal(t, http.StatusCreated, status, body)
	var org map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &org))
	id, _ := org["id"].(string) //nolint:errcheck // пустой идентификатор уронит проверку ниже
	return id, a.idp.Token(t, user, uuid.MustParse(id))
}

// US-210: в организации один владелец — попытка понизить его роль либо
// исключить его отклоняется (409) с указанием причины в detail; роль не
// меняется. Повтор с тем же исходом — та же причина.
func TestServe_US210_LastOwner(t *testing.T) {
	a, base := startApp(t)
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	member := base + "/api/v1/organizations/" + orgID + "/members/" + owner.String()

	for _, req := range []struct{ method, body string }{
		{http.MethodPatch, `{"role":"admin"}`},
		{http.MethodDelete, ""},
	} {
		status, body := bearer(t, req.method, member, token, req.body)
		require.Equal(t, http.StatusConflict, status, body)
		var p map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &p))
		assert.Equal(t, "https://api.alveola.ru/problems/conflict", p["type"])
		assert.Contains(t, p["detail"], "последнего владельца нельзя исключить или понизить", req.method)
	}

	status, body := bearer(t, http.MethodGet, base+"/api/v1/organizations/"+orgID+"/members", token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"role":"owner"`, "роль владельца не изменилась")
}
