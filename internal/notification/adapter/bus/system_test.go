package bus_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/bus"
	"alveola/internal/notification/adapter/bus/mocks"
	"alveola/internal/notification/domain"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
)

func cipher(t *testing.T) *crypto.Cipher {
	t.Helper()
	c, err := crypto.New([]byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)
	return c
}

// invitationEvent — запрос письма-приглашения так, как его публикует
// модуль tenant: токен запечатан ключом платформы с AAD = request_id.
func invitationEvent(t *testing.T, c *crypto.Cipher, tenant uuid.UUID, token string,
	edit func(*notificationport.NotificationRequested)) msgbus.Event {
	t.Helper()
	id := uuid.New()
	sealed, err := c.Seal([]byte(token), []byte(id.String()))
	require.NoError(t, err)
	channel, address := notificationport.ChannelEmail, "guest@example.test"
	v := notificationport.NotificationRequested{
		RequestID: id, TenantID: tenant, Template: notificationport.TemplateInvitation,
		Recipient: notificationport.Recipient{Channel: &channel, Address: &address},
		Params: map[string]string{
			notificationport.ParamOrganizationName:      "Гимназия № 1",
			notificationport.ParamRole:                  "ADMIN",
			notificationport.ParamExpiresAt:             "2026-10-10T09:00:00Z",
			notificationport.ParamSealedInvitationToken: base64.RawURLEncoding.EncodeToString(sealed),
		},
		RequestedAt: msgbus.At(time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)),
	}
	if edit != nil {
		edit(&v)
	}
	payload, err := json.Marshal(v)
	require.NoError(t, err)
	return msgbus.Event{
		ID: uuid.New(), Topic: notificationport.TopicNotificationRequested, Type: notificationport.EventTypeNotificationRequested,
		TenantID: tenant, Key: tenant.String(), Payload: payload,
	}
}

// Приглашение: адресат, подстановки и распечатанный токен — службе
// доставки; ключ идемпотентности — request_id.
func TestSystem_DispatchesInvitation(t *testing.T) {
	t.Parallel()
	c := cipher(t)
	tenant, opened := uuid.New(), "токен-приглашения"
	e := invitationEvent(t, c, tenant, opened, nil)
	var v notificationport.NotificationRequested
	require.NoError(t, json.Unmarshal(e.Payload, &v))
	dispatch := mocks.NewSystemDispatcher(t)
	dispatch.EXPECT().SendSystem(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, n domain.SystemNotification) error {
			assert.Equal(t, domain.SystemNotification{
				RequestID: v.RequestID, TenantID: tenant, Template: domain.TemplateInvitation,
				Channel: domain.ChannelEmail, Address: "guest@example.test", OrganizationName: "Гимназия № 1",
				Role: "ADMIN", ExpiresAt: time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC), Secret: opened,
			}, n)
			return nil
		}).Once()
	require.NoError(t, bus.NewSystem(dispatch, c).HandleNotificationRequested(t.Context(), e))
}

// Дефекты запроса — в очередь неразобранных без повтора: организация в
// теле не совпадает с заголовком, нет request_id, адресат не адрес
// почты, токен не распечатывается (чужой ключ, иной request_id), нет
// подстановок. Неизвестный этой версии шаблон и чужой тип события —
// пропускаются.
func TestSystem_Defects(t *testing.T) {
	t.Parallel()
	c := cipher(t)
	tenant := uuid.New()
	other, err := crypto.New([]byte("fedcba9876543210fedcba9876543210"))
	require.NoError(t, err)
	for name, e := range map[string]msgbus.Event{
		"организация": func() msgbus.Event {
			e := invitationEvent(t, c, uuid.New(), "t", nil)
			e.TenantID = tenant
			return e
		}(),
		"request_id": invitationEvent(t, c, tenant, "t", func(v *notificationport.NotificationRequested) { v.RequestID = uuid.Nil }),
		"адресат": invitationEvent(t, c, tenant, "t", func(v *notificationport.NotificationRequested) {
			ch := notificationport.ChannelSMS
			v.Recipient.Channel = &ch
		}),
		"чужой ключ": invitationEvent(t, other, tenant, "t", nil),
		"иной request_id": invitationEvent(t, c, tenant, "t", func(v *notificationport.NotificationRequested) {
			v.RequestID = uuid.New()
		}),
		"подстановки": invitationEvent(t, c, tenant, "t", func(v *notificationport.NotificationRequested) {
			delete(v.Params, notificationport.ParamExpiresAt)
		}),
	} {
		err := bus.NewSystem(mocks.NewSystemDispatcher(t), c).HandleNotificationRequested(t.Context(), e)
		var defect *msgbus.DefectError
		assert.ErrorAs(t, err, &defect, name)
	}

	unknown := invitationEvent(t, c, tenant, "t", func(v *notificationport.NotificationRequested) { v.Template = "PAYMENT_FAILED" })
	require.NoError(t, bus.NewSystem(mocks.NewSystemDispatcher(t), c).HandleNotificationRequested(t.Context(), unknown))
	foreign := invitationEvent(t, c, tenant, "t", nil)
	foreign.Type = "alveola.notification.v2.Other"
	require.NoError(t, bus.NewSystem(mocks.NewSystemDispatcher(t), c).HandleNotificationRequested(t.Context(), foreign))
}
