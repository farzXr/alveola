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

// US-611 (Gateway): перечень своих каналов — пользователь и организация
// из токена, адрес только по маске, провайдер и момент подтверждения —
// у тех, у кого есть; курсор следующей страницы. Наблюдатель видит свои
// каналы (x-required-permission self).
func TestListContactChannels(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user := uuid.New(), uuid.New()
	email, push := uuid.New(), uuid.New()
	at := time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)
	e.notifications.EXPECT().ListContactChannels(mock.Anything, notificationport.ListContactChannelsRequest{
		TenantID: tenant, UserID: user, Page: notificationport.PageRequest{Limit: 20},
	}).Return(notificationport.ListContactChannelsResponse{Channels: []notificationport.ContactChannel{
		{ChannelID: email, TenantID: tenant, UserID: user, Channel: notificationport.ChannelEmail,
			MaskedAddress: "o***@example.test", VerificationStatus: notificationport.VerificationVerified, VerifiedAt: at},
		{ChannelID: push, TenantID: tenant, UserID: user, Channel: notificationport.ChannelPush,
			PushProvider: notificationport.PushWebPush, MaskedAddress: "fcm.googleapis.com/…a1b2",
			VerificationStatus: notificationport.VerificationPending},
	}, Page: notificationport.PageResponse{NextCursor: push.String()}}, nil).Once()

	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/notifications/channels?limit=20",
		e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[
		{"id":"`+email.String()+`","channel":"email","maskedAddress":"o***@example.test","verificationStatus":"verified",
		 "verifiedAt":"2026-10-04T09:00:00Z"},
		{"id":"`+push.String()+`","channel":"push","pushProvider":"webpush","maskedAddress":"fcm.googleapis.com/…a1b2",
		 "verificationStatus":"pending"}],"nextCursor":"`+push.String()+`"}`, string(body))
}

// FR-28a (Gateway): добавление — 201 с Location канала; канал и провайдер
// контракта (нижний регистр) — перечнем порта; адрес передаётся модулю,
// в ответе — только маска. Неизвестный канал — 422 до порта; ошибки
// модуля — его видом (422 с пояснением, 429).
func TestCreateContactChannel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, id := uuid.New(), uuid.New(), uuid.New()
	e.notifications.EXPECT().AddContactChannel(mock.Anything, notificationport.AddContactChannelRequest{
		TenantID: tenant, UserID: user, Channel: notificationport.ChannelPush, PushProvider: notificationport.PushWebPush,
		Address: `{"endpoint":"https://fcm.googleapis.com/fcm/send/a1b2"}`,
	}).Return(notificationport.AddContactChannelResponse{Channel: notificationport.ContactChannel{ChannelID: id,
		Channel: notificationport.ChannelPush, PushProvider: notificationport.PushWebPush,
		MaskedAddress: "fcm.googleapis.com/…a1b2", VerificationStatus: notificationport.VerificationPending}}, nil).Once()
	token := e.idp.Token(t, user, tenant)
	path := "/api/v1/organizations/" + tenant.String() + "/notifications/channels"

	status, header, body := e.do(t, http.MethodPost, path, token,
		`{"channel":"push","pushProvider":"webpush","address":"{\"endpoint\":\"https://fcm.googleapis.com/fcm/send/a1b2\"}"}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	assert.Equal(t, path+"/"+id.String(), header.Get("Location"))
	assert.JSONEq(t, `{"id":"`+id.String()+`","channel":"push","pushProvider":"webpush",
		"maskedAddress":"fcm.googleapis.com/…a1b2","verificationStatus":"pending"}`, string(body))
	assert.NotContains(t, string(body), "a1b2\"}", "адрес целиком не возвращается")

	status, _, body = e.do(t, http.MethodPost, path, token, `{"channel":"pigeon","address":"x"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, string(body))
	status, _, body = e.do(t, http.MethodPost, path, token, `{"channel":"push","pushProvider":"carrier","address":"x"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, string(body))

	e.notifications.EXPECT().AddContactChannel(mock.Anything, mock.Anything).Return(notificationport.AddContactChannelResponse{},
		apperr.Explained(apperr.Invalid, errors.New("нет провайдера"), "Этот канал оповещений пока недоступен.")).Once()
	status, _, body = e.do(t, http.MethodPost, path, token, `{"channel":"sms","address":"+79990000000"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, string(body))
	assert.Equal(t, "Этот канал оповещений пока недоступен.", problemOf(t, body)["detail"])
}

// FR-28a (Gateway): подтверждение — код из тела, канал из пути,
// пользователь из токена; неразбираемый идентификатор — 404 до порта;
// исчерпанные попытки — 429 с Retry-After.
func TestVerifyContactChannel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, id := uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)
	e.notifications.EXPECT().VerifyContactChannel(mock.Anything, notificationport.VerifyContactChannelRequest{
		ChannelID: id, TenantID: tenant, UserID: user, VerificationCode: "123456",
	}).Return(notificationport.VerifyContactChannelResponse{Channel: notificationport.ContactChannel{ChannelID: id,
		Channel: notificationport.ChannelPush, PushProvider: notificationport.PushWebPush, MaskedAddress: "m",
		VerificationStatus: notificationport.VerificationVerified, VerifiedAt: at}}, nil).Once()
	token := e.idp.Token(t, user, tenant)
	base := "/api/v1/organizations/" + tenant.String() + "/notifications/channels/"

	status, _, body := e.do(t, http.MethodPost, base+id.String()+"/verify", token, `{"code":"123456"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"id":"`+id.String()+`","channel":"push","pushProvider":"webpush","maskedAddress":"m",
		"verificationStatus":"verified","verifiedAt":"2026-10-04T09:00:00Z"}`, string(body))

	status, _, body = e.do(t, http.MethodPost, base+"not-a-uuid/verify", token, `{"code":"123456"}`)
	require.Equal(t, http.StatusNotFound, status, string(body))

	e.notifications.EXPECT().VerifyContactChannel(mock.Anything, mock.Anything).Return(
		notificationport.VerifyContactChannelResponse{}, apperr.Limited(apperr.RateLimit{Limit: 5,
			ResetAt: time.Now().Add(10 * time.Minute), RetryAfter: 10 * time.Minute}, errors.New("попытки"))).Once()
	status, header, body := e.do(t, http.MethodPost, base+id.String()+"/verify", token, `{"code":"000000"}`)
	require.Equal(t, http.StatusTooManyRequests, status, string(body))
	assert.Equal(t, "600", header.Get("Retry-After"))
}

// FR-28a (Gateway): удаление — 204; канал другого пользователя или
// несуществующий — 404 из модуля, неразбираемый идентификатор — 404 до
// порта; адрес учётной записи — 409 с пояснением.
func TestRemoveContactChannel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, id, account := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.notifications.EXPECT().RemoveContactChannel(mock.Anything, notificationport.RemoveContactChannelRequest{
		ChannelID: id, TenantID: tenant, UserID: user}).Return(notificationport.RemoveContactChannelResponse{Removed: true}, nil).Once()
	e.notifications.EXPECT().RemoveContactChannel(mock.Anything, notificationport.RemoveContactChannelRequest{
		ChannelID: account, TenantID: tenant, UserID: user}).Return(notificationport.RemoveContactChannelResponse{},
		apperr.Explained(apperr.Conflict, errors.New("адрес учётной записи"), "Гарантированный канал.")).Once()
	token := e.idp.Token(t, user, tenant)
	base := "/api/v1/organizations/" + tenant.String() + "/notifications/channels/"

	status, _, body := e.do(t, http.MethodDelete, base+id.String(), token, "")
	require.Equal(t, http.StatusNoContent, status, string(body))
	status, _, body = e.do(t, http.MethodDelete, base+account.String(), token, "")
	require.Equal(t, http.StatusConflict, status, string(body))
	assert.Equal(t, "Гарантированный канал.", problemOf(t, body)["detail"])
	status, _, body = e.do(t, http.MethodDelete, base+"not-a-uuid", token, "")
	require.Equal(t, http.StatusNotFound, status, "неразбираемый идентификатор — как несуществующий: %s", body)
}

// Чужая организация в пути — 404 до порта (tenantctx): каналы
// пользователя доступны только в организации его токена.
func TestContactChannels_ForeignOrganization(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgOwner)
	token := e.idp.Token(t, uuid.New(), uuid.New())
	status, _, body := e.get(t, "/api/v1/organizations/"+uuid.NewString()+"/notifications/channels", token)
	require.Equal(t, http.StatusNotFound, status, string(body))
}

// US-903, NFR-COMPL-3 (Gateway): параметры push — предупреждение о
// трансграничной передаче с версией; ключа VAPID нет (канал push на
// сервере выключен) — webPush null и пустой перечень провайдеров;
// разрешение владельца организации — из настройки push модуля (R2.7.3).
// Версия принятого предупреждения из тела добавления push-подписки
// передаётся модулю.
func TestPushConfigAndConsent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user := uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	org := "/api/v1/organizations/" + tenant.String() + "/notifications"
	e.notifications.EXPECT().GetPushConfig(mock.Anything, notificationport.GetPushConfigRequest{TenantID: tenant}).
		Return(notificationport.GetPushConfigResponse{OrganizationEnabled: true, CrossBorderNotice: notificationport.PushNotice{
			Version: notificationport.CrossBorderNoticeVersion, Text: notificationport.CrossBorderNoticeText}}, nil).Once()

	status, _, body := e.get(t, org+"/push-config", token)
	require.Equal(t, http.StatusOK, status, string(body))
	var cfg struct {
		WebPush             *map[string]string `json:"webPush"`
		CrossBorderNotice   struct{ Version, Text string }
		Providers           []string `json:"providers"`
		OrganizationEnabled bool     `json:"organizationEnabled"`
	}
	require.NoError(t, json.Unmarshal(body, &cfg))
	assert.Nil(t, cfg.WebPush, "ключа VAPID нет — канал push выключен")
	assert.Empty(t, cfg.Providers, "провайдеров нет")
	assert.True(t, cfg.OrganizationEnabled)
	assert.Equal(t, notificationport.CrossBorderNoticeVersion, cfg.CrossBorderNotice.Version)
	assert.Contains(t, cfg.CrossBorderNotice.Text, "Роскомнадзор")
	assert.Contains(t, cfg.CrossBorderNotice.Text, "RuStore Push")

	id := uuid.New()
	e.notifications.EXPECT().AddContactChannel(mock.Anything, notificationport.AddContactChannelRequest{
		TenantID: tenant, UserID: user, Channel: notificationport.ChannelPush, PushProvider: notificationport.PushWebPush,
		Address: "{}", ConsentVersion: notificationport.CrossBorderNoticeVersion,
	}).Return(notificationport.AddContactChannelResponse{Channel: notificationport.ContactChannel{ChannelID: id,
		Channel: notificationport.ChannelPush, PushProvider: notificationport.PushWebPush, MaskedAddress: "m",
		VerificationStatus: notificationport.VerificationPending, ConsentVersion: notificationport.CrossBorderNoticeVersion,
		ConsentAt: time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)}}, nil).Once()
	status, _, body = e.do(t, http.MethodPost, org+"/channels", token,
		`{"channel":"push","pushProvider":"webpush","address":"{}","consentVersion":"`+notificationport.CrossBorderNoticeVersion+`"}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	assert.Contains(t, string(body), `"consentVersion":"`+notificationport.CrossBorderNoticeVersion+`"`)
	assert.Contains(t, string(body), `"consentAt":"2026-10-04T09:00:00Z"`)
}

// FR-28a, SA/10-role-policy.md (Gateway, R1.3.8): свои каналы и
// параметры push — право self: участник с ролью только на площадке (без
// роли организации) перечисляет, добавляет, подтверждает и удаляет свои
// каналы и получает параметры push-подписки. Модулю передаётся
// пользователь токена — канал другого пользователя модуль не находит, и
// ответ — 404. Участник без ролей вовсе — 404 до модуля, как у перечней
// организации.
func TestContactChannels_SiteRoleOnly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, user, noRoles := uuid.New(), uuid.New(), uuid.New()
	own, foreign := uuid.New(), uuid.New()
	e.roles.EXPECT().Roles(mock.Anything, tenant, user).
		Return(authz.Roles{Sites: map[uuid.UUID]authz.SiteRole{uuid.New(): authz.SiteViewer}}, nil).Maybe()
	e.roles.EXPECT().Roles(mock.Anything, tenant, noRoles).Return(authz.Roles{}, nil).Maybe()
	e.notifications.EXPECT().ListContactChannels(mock.Anything, notificationport.ListContactChannelsRequest{
		TenantID: tenant, UserID: user}).Return(notificationport.ListContactChannelsResponse{}, nil).Once()
	e.notifications.EXPECT().GetPushConfig(mock.Anything, notificationport.GetPushConfigRequest{TenantID: tenant}).
		Return(notificationport.GetPushConfigResponse{OrganizationEnabled: true}, nil).Once()
	e.notifications.EXPECT().AddContactChannel(mock.Anything, notificationport.AddContactChannelRequest{
		TenantID: tenant, UserID: user, Channel: notificationport.ChannelPush, PushProvider: notificationport.PushWebPush,
		Address: "{}", ConsentVersion: notificationport.CrossBorderNoticeVersion,
	}).Return(notificationport.AddContactChannelResponse{Channel: notificationport.ContactChannel{ChannelID: own,
		Channel: notificationport.ChannelPush, PushProvider: notificationport.PushWebPush, MaskedAddress: "m",
		VerificationStatus: notificationport.VerificationPending}}, nil).Once()
	e.notifications.EXPECT().VerifyContactChannel(mock.Anything, notificationport.VerifyContactChannelRequest{
		ChannelID: own, TenantID: tenant, UserID: user, VerificationCode: "123456",
	}).Return(notificationport.VerifyContactChannelResponse{Channel: notificationport.ContactChannel{ChannelID: own,
		Channel: notificationport.ChannelPush, PushProvider: notificationport.PushWebPush, MaskedAddress: "m",
		VerificationStatus: notificationport.VerificationVerified}}, nil).Once()
	e.notifications.EXPECT().RemoveContactChannel(mock.Anything, notificationport.RemoveContactChannelRequest{
		ChannelID: own, TenantID: tenant, UserID: user}).Return(notificationport.RemoveContactChannelResponse{Removed: true}, nil).Once()
	e.notifications.EXPECT().RemoveContactChannel(mock.Anything, notificationport.RemoveContactChannelRequest{
		ChannelID: foreign, TenantID: tenant, UserID: user}).Return(notificationport.RemoveContactChannelResponse{},
		apperr.Wrap(apperr.NotFound, errors.New("канал другого пользователя"))).Once()
	token := e.idp.Token(t, user, tenant)
	org := "/api/v1/organizations/" + tenant.String() + "/notifications"

	status, _, body := e.get(t, org+"/channels", token)
	require.Equal(t, http.StatusOK, status, "перечень своих каналов роли площадки: %s", body)
	status, _, body = e.get(t, org+"/push-config", token)
	require.Equal(t, http.StatusOK, status, "параметры push роли площадки: %s", body)
	status, _, body = e.do(t, http.MethodPost, org+"/channels", token,
		`{"channel":"push","pushProvider":"webpush","address":"{}","consentVersion":"`+notificationport.CrossBorderNoticeVersion+`"}`)
	require.Equal(t, http.StatusCreated, status, "подписка на push роли площадки: %s", body)
	status, _, body = e.do(t, http.MethodPost, org+"/channels/"+own.String()+"/verify", token, `{"code":"123456"}`)
	require.Equal(t, http.StatusOK, status, body)
	status, _, body = e.do(t, http.MethodDelete, org+"/channels/"+own.String(), token, "")
	require.Equal(t, http.StatusNoContent, status, body)
	status, _, body = e.do(t, http.MethodDelete, org+"/channels/"+foreign.String(), token, "")
	require.Equal(t, http.StatusNotFound, status, "канал другого пользователя — 404: %s", body)

	stranger := e.idp.Token(t, noRoles, tenant)
	for _, r := range []struct{ method, path, body string }{
		{http.MethodGet, "/channels", ""},
		{http.MethodGet, "/push-config", ""},
		{http.MethodPost, "/channels", `{"channel":"push","pushProvider":"webpush","address":"{}"}`},
		{http.MethodPost, "/channels/" + own.String() + "/verify", `{"code":"123456"}`},
		{http.MethodDelete, "/channels/" + own.String(), ""},
	} {
		status, _, body := e.do(t, r.method, org+r.path, stranger, r.body)
		require.Equal(t, http.StatusNotFound, status, "%s %s без ролей: %s", r.method, r.path, body)
	}
}
