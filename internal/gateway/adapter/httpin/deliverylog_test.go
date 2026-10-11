package httpin_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/authz"
)

// US-608 (Gateway): журнал доставки — адресат (null у приглашённого),
// канал, маска, время, результат и причина подавления; фильтры тревоги и
// площадок — порту; организация — из токена; наблюдатель журнал видит
// (organization.view). Фильтр тревоги не-UUID — пустой журнал без
// обращения к порту.
func TestListNotificationDeliveries(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, alert, site := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	sent, suppressed, invitation := uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 4, 9, 0, 5, 0, time.UTC)
	e.notifications.EXPECT().GetNotificationLog(mock.Anything, notificationport.GetNotificationLogRequest{
		TenantID: tenant, AlertID: alert,
		SiteFilter: notificationport.SiteFilter{SiteIDs: []uuid.UUID{site}, IncludeUnassigned: true},
		Page:       notificationport.PageRequest{Limit: 10},
	}).Return(notificationport.GetNotificationLogResponse{Deliveries: []notificationport.NotificationDelivery{
		{DeliveryID: sent, AlertID: alert, SiteID: site, UserID: user, Channel: notificationport.ChannelEmail,
			MaskedAddress: "o***@example.test", Status: "SENT", Attempt: 1, SentAt: at},
		{DeliveryID: suppressed, AlertID: alert, UserID: user, Channel: notificationport.ChannelEmail,
			MaskedAddress: "o***@example.test", Status: "SUPPRESSED", SuppressionReason: "ALERT_ACKNOWLEDGED",
			RepeatIndex: 1},
		{DeliveryID: invitation, Channel: notificationport.ChannelEmail, MaskedAddress: "g***@example.test",
			Status: "FAILED", FailureReason: "SMTP 550", Attempt: 1},
	}, Page: notificationport.PageResponse{NextCursor: invitation.String()}}, nil).Once()

	token := e.idp.Token(t, uuid.New(), tenant)
	base := "/api/v1/organizations/" + tenant.String() + "/notifications/log"
	q := url.Values{"alertId": {alert.String()}, "siteIds": {site.String()}, "includeUnassigned": {"true"}, "limit": {"10"}}
	status, _, body := e.get(t, base+"?"+q.Encode(), token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[
		{"id":"`+sent.String()+`","alertId":"`+alert.String()+`","siteId":"`+site.String()+`","userId":"`+user.String()+`",
		 "channel":"email","maskedAddress":"o***@example.test","status":"sent","attempt":1,"repeatIndex":0,
		 "sentAt":"2026-10-04T09:00:05Z"},
		{"id":"`+suppressed.String()+`","alertId":"`+alert.String()+`","userId":"`+user.String()+`","channel":"email",
		 "maskedAddress":"o***@example.test","status":"suppressed","suppressionReason":"alertAcknowledged",
		 "attempt":0,"repeatIndex":1},
		{"id":"`+invitation.String()+`","userId":null,"channel":"email","maskedAddress":"g***@example.test",
		 "status":"failed","failureReason":"SMTP 550","attempt":1,"repeatIndex":0}
	],"nextCursor":"`+invitation.String()+`"}`, string(body))

	status, _, body = e.get(t, base+"?alertId=not-a-uuid", token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[]}`, string(body))
}
