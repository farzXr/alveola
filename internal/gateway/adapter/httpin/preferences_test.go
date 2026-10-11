package httpin_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// put — PUT с заголовком If-Match ifMatch («-» — без заголовка).
func (e *env) put(t *testing.T, path, token, ifMatch, body string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, e.srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	req.Header.Set("Authorization", "Bearer "+token)
	if ifMatch != "-" {
		req.Header.Set("If-Match", ifMatch)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, out
}

// US-604 (Gateway): свои настройки — пользователь и организация из
// токена (наблюдатель — тоже, x-required-permission self); версия — в
// ETag; изменение — полная замена (маска — все поля) с If-Match запроса,
// новая версия — в ETag ответа. Без If-Match — 428, с пустым — 400, оба
// без вызова модуля; устаревшая версия (412) и канал без контакта (400) —
// ответы модуля; неизвестный канал — 422.
func TestNotificationPreferences(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user := uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	path := "/api/v1/organizations/" + tenant.String() + "/notifications/preferences"
	e.notifications.EXPECT().GetChannelPreferences(mock.Anything, notificationport.GetChannelPreferencesRequest{
		TenantID: tenant, UserID: user}).Return(notificationport.GetChannelPreferencesResponse{
		Preferences: notificationport.ChannelPreferences{Channels: []notificationport.Channel{notificationport.ChannelEmail,
			notificationport.ChannelPush}, CriticalChannelDuringDND: notificationport.ChannelEmail, ETag: `"v1"`}}, nil).Once()
	status, h, body := e.do(t, http.MethodGet, path, token, "")
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Equal(t, `"v1"`, h.Get("ETag"))
	assert.JSONEq(t, `{"channels":["email","push"],"criticalChannelDuringDnd":"email"}`, string(body))

	e.notifications.EXPECT().SetChannelPreferences(mock.Anything, notificationport.SetChannelPreferencesRequest{
		TenantID: tenant, UserID: user, IfMatch: `"v1"`,
		Preferences: notificationport.ChannelPreferences{Channels: []notificationport.Channel{notificationport.ChannelEmail},
			DoNotDisturb:             &notificationport.DoNotDisturbWindow{From: "22:00", To: "07:00", Timezone: "Europe/Moscow"},
			CriticalChannelDuringDND: notificationport.ChannelPush},
		UpdateMask: []string{notificationport.PreferenceFieldChannels, notificationport.PreferenceFieldDoNotDisturb,
			notificationport.PreferenceFieldCriticalChannel},
	}).Return(notificationport.SetChannelPreferencesResponse{Preferences: notificationport.ChannelPreferences{
		Channels:                 []notificationport.Channel{notificationport.ChannelEmail},
		DoNotDisturb:             &notificationport.DoNotDisturbWindow{From: "22:00", To: "07:00", Timezone: "Europe/Moscow"},
		CriticalChannelDuringDND: notificationport.ChannelPush, ETag: `"v2"`}}, nil).Once()
	body1 := `{"channels":["email"],"doNotDisturb":{"from":"22:00","to":"07:00","timezone":"Europe/Moscow"},"criticalChannelDuringDnd":"push"}`
	status, h, body = e.put(t, path, token, `"v1"`, body1)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Equal(t, `"v2"`, h.Get("ETag"))
	assert.JSONEq(t, body1, string(body))

	status, _, body = e.put(t, path, token, "-", body1)
	require.Equal(t, http.StatusPreconditionRequired, status, "без If-Match: %s", body)
	status, _, body = e.put(t, path, token, "", body1)
	require.Equal(t, http.StatusBadRequest, status, "пустой If-Match — ошибка разбора параметра: %s", body)

	e.notifications.EXPECT().SetChannelPreferences(mock.Anything, mock.Anything).Return(notificationport.SetChannelPreferencesResponse{},
		apperr.Explained(apperr.PreconditionFailed, errors.New("x"), "Настройки изменены в другом окне.")).Once()
	status, _, body = e.put(t, path, token, `"v0"`, body1)
	require.Equal(t, http.StatusPreconditionFailed, status, string(body))
	e.notifications.EXPECT().SetChannelPreferences(mock.Anything, mock.Anything).Return(notificationport.SetChannelPreferencesResponse{},
		apperr.Explained(apperr.BadRequest, errors.New("x"), "Для канала «push» нет подтверждённого контакта.")).Once()
	status, _, body = e.put(t, path, token, `"v2"`, `{"channels":["push"],"criticalChannelDuringDnd":"email"}`)
	require.Equal(t, http.StatusBadRequest, status, string(body))
	assert.Contains(t, problemOf(t, body)["detail"], "нет подтверждённого контакта")

	status, _, body = e.put(t, path, token, `"v2"`, `{"channels":["fax"],"criticalChannelDuringDnd":"email"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, string(body))
}
