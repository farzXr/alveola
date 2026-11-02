package httpin_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// EN-R2.7c (Gateway, R2.7.3): владелец читает настройку push организации
// с действующим текстом предупреждения владельцу и включает push с
// версией принятого текста; запрос модулю — организация и пользователь
// токена. Отказ модуля (не та версия) — 422 с указателем.
func TestPushPolicy_Owner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user := uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	path := "/api/v1/organizations/" + tenant.String() + "/notifications/push-policy"
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)

	e.notifications.EXPECT().GetPushPolicy(mock.Anything, notificationport.GetPushPolicyRequest{TenantID: tenant}).
		Return(notificationport.GetPushPolicyResponse{Policy: notificationport.PushPolicy{TenantID: tenant,
			OwnerNotice: notificationport.PushNotice{Version: notificationport.OwnerPushNoticeVersion,
				Text: notificationport.OwnerPushNoticeText}}}, nil).Once()
	status, _, body := e.get(t, path, token)
	require.Equal(t, http.StatusOK, status, string(body))
	var p struct {
		Enabled, Decided      bool
		AcceptedNoticeVersion *string `json:"acceptedNoticeVersion"`
		ChangedBy             *string `json:"changedBy"`
		OwnerNotice           struct{ Version, Text string }
	}
	require.NoError(t, json.Unmarshal(body, &p))
	assert.False(t, p.Enabled)
	assert.False(t, p.Decided)
	assert.Nil(t, p.AcceptedNoticeVersion)
	assert.Nil(t, p.ChangedBy)
	assert.Equal(t, notificationport.OwnerPushNoticeVersion, p.OwnerNotice.Version)
	assert.Contains(t, p.OwnerNotice.Text, "Роскомнадзор")

	e.notifications.EXPECT().SetPushPolicy(mock.Anything, notificationport.SetPushPolicyRequest{TenantID: tenant,
		UserID: user, Enabled: true, OwnerNoticeVersion: notificationport.OwnerPushNoticeVersion}).
		Return(notificationport.SetPushPolicyResponse{Policy: notificationport.PushPolicy{TenantID: tenant, Enabled: true,
			Decided: true, AcceptedNoticeVersion: notificationport.OwnerPushNoticeVersion, ChangedBy: user,
			ChangedAt: at}}, nil).Once()
	status, _, body = e.do(t, http.MethodPut, path, token,
		`{"enabled":true,"ownerNoticeVersion":"`+notificationport.OwnerPushNoticeVersion+`"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"enabled":true`)
	assert.Contains(t, string(body), `"decided":true`)
	assert.Contains(t, string(body), `"changedBy":"`+user.String()+`"`)
	assert.Contains(t, string(body), `"changedAt":"2026-10-25T09:00:00Z"`)

	e.notifications.EXPECT().SetPushPolicy(mock.Anything, notificationport.SetPushPolicyRequest{TenantID: tenant,
		UserID: user, Enabled: true}).
		Return(notificationport.SetPushPolicyResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/ownerNoticeVersion", Detail: "примите предупреждение", Code: "consent-required"})).Once()
	status, _, body = e.do(t, http.MethodPut, path, token, `{"enabled":true}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, string(body))
	assert.Contains(t, string(body), "/ownerNoticeVersion")
}

// EN-R2.7c, SA/10 (Gateway): настройку push видит и меняет только
// владелец (organization.manage_billing) — администратору и участнику с
// ролью площадки 403, до модуля запрос не доходит.
func TestPushPolicy_OnlyOwner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgAdmin)
	tenant := uuid.New()
	token := e.idp.Token(t, uuid.New(), tenant)
	path := "/api/v1/organizations/" + tenant.String() + "/notifications/push-policy"
	status, _, body := e.get(t, path, token)
	require.Equal(t, http.StatusForbidden, status, string(body))
	status, _, body = e.do(t, http.MethodPut, path, token, `{"enabled":false}`)
	require.Equal(t, http.StatusForbidden, status, string(body))
}

// EN-R2.7c (Gateway): push не разрешён владельцем — добавление
// push-канала отвечает 409 с пояснением модуля; конфигурация push
// показывает organizationEnabled = false и подключённые провайдеры в
// порядке резидентности.
func TestPushPolicy_ChannelRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user := uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	org := "/api/v1/organizations/" + tenant.String() + "/notifications"
	e.notifications.EXPECT().GetPushConfig(mock.Anything, notificationport.GetPushConfigRequest{TenantID: tenant}).
		Return(notificationport.GetPushConfigResponse{Providers: []notificationport.PushProvider{notificationport.PushFCM,
			notificationport.PushWebPush, notificationport.PushRuStore}}, nil).Once()
	status, _, body := e.get(t, org+"/push-config", token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"organizationEnabled":false`)
	assert.Contains(t, string(body), `"providers":["rustore","webpush","fcm"]`)

	e.notifications.EXPECT().AddContactChannel(mock.Anything, mock.Anything).Return(
		notificationport.AddContactChannelResponse{},
		apperr.Explained(apperr.Conflict, errors.New("push не включён"), "Push-уведомления в организации ещё не включены.")).Once()
	status, _, body = e.do(t, http.MethodPost, org+"/channels", token,
		`{"channel":"push","pushProvider":"rustore","address":"tok","consentVersion":"`+notificationport.CrossBorderNoticeVersion+`"}`)
	require.Equal(t, http.StatusConflict, status, string(body))
	assert.Contains(t, string(body), "ещё не включены")
}
