//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// US-106, FR-48a: «Given я являюсь пользователем платформы, When я подаю
// запрос на выгрузку, Then он исполняется в законный срок; When я подаю
// запрос на уничтожение и не являюсь единственным владельцем
// организации, Then профиль анонимизируется, а каналы связи удаляются».
//
// Участник подаёт заявку на выгрузку — 202 со сроком 12 дней и Location;
// по нему — готовый архив с его участием и каналом, без данных владельца.
// Единственный владелец удалить себя не может — 409. Участник подаёт
// заявку на уничтожение — 202 со сроком 30 дней: он исключён (адрес
// затёрт), учётная запись Keycloak удалена, канал отозван с затёртым
// адресом, архив его выгрузки удалён; заявка ждёт истечения копий адреса
// вне таблиц (шаг copies). Перечень заявок организации заявок субъекта не
// показывает.
func TestServe_US106_SubjectRights(t *testing.T) {
	a, kc, base := startAppWithErasure(t)
	ownerID := kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{
		Email: "owner-" + uuid.NewString()[:8] + "@example.test", EmailVerified: true,
	})
	owner := uuid.MustParse(ownerID)
	orgID, ownerToken := createOrgWithToken(t, a, base, owner)
	tenant := uuid.MustParse(orgID)
	memberEmail := "member-" + uuid.NewString()[:8] + "@example.test"
	memberID := kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{
		Email: memberEmail, EmailVerified: true, Attributes: map[string][]string{"tenant_id": {orgID}},
	})
	member := uuid.MustParse(memberID)
	insertMember(t, a, orgID, member, memberEmail, "VIEWER")
	token := a.idp.Token(t, member, tenant)
	status, body := bearer(t, http.MethodGet, base+"/api/v1/organizations/"+orgID+"/notifications/channels", token, "")
	require.Equal(t, http.StatusOK, status, body)
	require.Contains(t, body, `"channel":"email"`, "канал адреса учётной записи заведён")

	// Выгрузка своих данных.
	code, header := rawPost(t, base+"/api/v1/me/export", token, "")
	require.Equal(t, http.StatusAccepted, code)
	location := header.Get("Location")
	require.True(t, strings.HasPrefix(location, "/api/v1/me/data-requests/"), location)
	var export dataRequestJSON
	require.Eventually(t, func() bool {
		status, body := bearer(t, http.MethodGet, base+location, token, "")
		require.Equal(t, http.StatusOK, status, body)
		require.NoError(t, json.Unmarshal([]byte(body), &export))
		require.NotEqual(t, "failed", export.Status, body)
		return export.Status == "ready"
	}, 60*time.Second, 200*time.Millisecond, "выгрузка субъекта не стала готовой")
	assert.Equal(t, 12*24*time.Hour, export.DueAt.Sub(export.RequestedAt), "срок — 12 календарных дней")
	require.NotNil(t, export.ExportURI)
	files := download(t, *export.ExportURI)
	for _, name := range []string{"manifest.json", "membership.json", "site_roles.json", "contact_channels.json",
		"notification_log.json"} {
		assert.Contains(t, files, name)
	}
	assert.Contains(t, string(files["membership.json"]), memberEmail)
	assert.NotContains(t, string(files["membership.json"]), owner.String(), "чужих данных в архиве нет")
	assert.Contains(t, string(files["contact_channels.json"]), `"MaskedAddress"`)
	assert.Contains(t, string(files["manifest.json"]), "alveola-subject-export/1")
	link := *export.ExportURI

	// Перечень заявок организации — без заявок субъекта; по пути
	// организации заявка субъекта не читается.
	status, body = bearer(t, http.MethodGet, base+"/api/v1/organizations/"+orgID+"/data-requests", ownerToken, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.NotContains(t, body, export.ID)
	status, _ = bearer(t, http.MethodGet, base+"/api/v1/organizations/"+orgID+"/data-requests/"+export.ID, ownerToken, "")
	assert.Equal(t, http.StatusNotFound, status)

	// Единственный владелец удалить себя не может (FR-50).
	status, body = bearer(t, http.MethodDelete, base+"/api/v1/me", ownerToken, "")
	require.Equal(t, http.StatusConflict, status, body)
	assert.Contains(t, problemBody(t, body)["detail"], "владелец")

	// Уничтожение своих данных.
	status, body = bearer(t, http.MethodDelete, base+"/api/v1/me", token, "")
	require.Equal(t, http.StatusAccepted, status, body)
	var deletion deletionJSON
	require.NoError(t, json.Unmarshal([]byte(body), &deletion))
	assert.Equal(t, "deletion", deletion.Kind)

	var (
		reqStatus   string
		steps       []byte
		userStatus  string
		sealedEmail []byte
		dueDays     float64
	)
	require.Eventually(t, func() bool {
		adminQuery(t, a, `SELECT status, steps::text::bytea, extract(epoch FROM due_at - requested_at) / 86400
			FROM tenants.data_requests WHERE request_id = $1`, []any{deletion.ID}, &reqStatus, &steps, &dueDays)
		return strings.Contains(string(steps), `"owner": "copies", "status": "PENDING"`) &&
			strings.Contains(string(steps), `"owner": "exports", "status": "DONE"`)
	}, 60*time.Second, 300*time.Millisecond, "шаги заявки субъекта")
	assert.Equal(t, "IN_PROGRESS", reqStatus, "ждёт истечения копий адреса: %s", steps)
	assert.InDelta(t, 30, dueDays, 0.001, "срок уничтожения — 30 дней")
	for _, owner := range []string{"identity", "notifications", "exports"} {
		assert.Contains(t, string(steps), `"owner": "`+owner+`", "status": "DONE"`)
	}
	adminQuery(t, a, `SELECT status, coalesce(email_ciphertext, '') FROM tenants.users WHERE user_id = $1`,
		[]any{member}, &userStatus, &sealedEmail)
	assert.Equal(t, "REMOVED", userStatus)
	assert.Empty(t, sealedEmail, "адрес участника затёрт")
	var active, withAddress int
	adminQuery(t, a, `SELECT count(*) FILTER (WHERE verification_status <> 'REVOKED'), count(*) FILTER (WHERE octet_length(address_ciphertext) > 0)
		FROM notifications.contact_channels WHERE user_id = $1`, []any{member}, &active, &withAddress)
	assert.Zero(t, active, "каналы отозваны")
	assert.Zero(t, withAddress, "адреса каналов стёрты")
	kc.Admin().RequireUserDeleted(t, testkit.KeycloakClientRealm, memberID)
	assert.Equal(t, http.StatusNotFound, linkStatus(t, link), "архив выгрузки субъекта удалён")
	var ownerStatus string
	adminQuery(t, a, `SELECT status FROM tenants.users WHERE user_id = $1`, []any{owner}, &ownerStatus)
	assert.Equal(t, "ACTIVE", ownerStatus, "данные организации и других участников не затронуты")
}
