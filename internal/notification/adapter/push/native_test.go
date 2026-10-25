package push_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/push"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/config"
	"alveola/internal/platform/testkit"
)

func newRuStore(t *testing.T) (*push.RuStore, *testkit.RuStorePush) {
	t.Helper()
	fake := testkit.NewRuStorePush(t)
	rs, err := push.NewRuStore(config.RuStorePush{ProjectID: fake.ProjectID, ServiceToken: config.Secret(fake.ServiceToken),
		BaseURL: fake.URL}, nil)
	require.NoError(t, err)
	return rs, fake
}

func newFCM(t *testing.T) (*push.FCM, *testkit.FCMPush) {
	t.Helper()
	fake := testkit.NewFCMPush(t)
	f, err := push.NewFCM(config.FCM{ServiceAccount: config.Secret(fake.ServiceAccount), BaseURL: fake.URL}, nil)
	require.NoError(t, err)
	return f, fake
}

func alertTask(token string, sev domain.Severity, repeat int32) delivery.Task {
	return delivery.Task{DeliveryID: uuid.New(), To: token, Alert: domain.AlertRef{AlertID: uuid.New(), TenantID: uuid.New(),
		DeviceID: uuid.New(), SiteID: uuid.New(), Kind: domain.AlertKindThresholdBreach, Severity: sev,
		Metric: domain.MetricCO2PPM, Value: 1400, Threshold: 1000, RepeatIndex: repeat}}
}

// FR-27a, NFR-COMPL-2, TC-NFR-COMPL2-02 (RuStore Push, R2.7.3): токен
// проверяется без разбора формата, маска — провайдер и хвост; сообщение о
// тревоге — нейтральное уведомление в канале «Тревоги» и данные с
// идентификатором тревоги: в теле нет ни устройства, ни площадки, ни
// значения показания, ни организации. Код подтверждения — сообщение без
// уведомления.
func TestRuStore_SendAndCode(t *testing.T) {
	t.Parallel()
	rs, fake := newRuStore(t)
	token, err := rs.Normalize("  rs-token-0123456789abcdef  ")
	require.NoError(t, err)
	assert.Equal(t, "rs-token-0123456789abcdef", token)
	assert.Equal(t, "RuStore …cdef", rs.Mask(token))
	assert.Equal(t, token, rs.DedupKey(token))
	for _, bad := range []string{"", "  ", "токен", "a b", strings.Repeat("x", 4097)} {
		_, err := rs.Normalize(bad)
		assert.Error(t, err, bad)
	}

	task := alertTask(token, domain.SeverityCritical, 0)
	_, err = rs.Send(t.Context(), task)
	require.NoError(t, err)
	m := fake.WaitMessage(t, token, push.TypeAlert, 0)
	assert.Equal(t, task.Alert.AlertID.String(), m.Data["alertId"])
	assert.Equal(t, "0", m.Data["repeatIndex"])
	assert.Equal(t, "Alveola", m.Title)
	assert.Contains(t, m.Body, "Сработала тревога")
	assert.Equal(t, push.AndroidChannelID, m.ChannelID)
	assert.Equal(t, "3600s", m.TTL)
	for _, leak := range []string{task.Alert.DeviceID.String(), task.Alert.SiteID.String(), task.Alert.TenantID.String(),
		"1400", "CO2"} {
		assert.NotContains(t, m.Raw, leak, "в теле сообщения нет содержательных данных")
	}

	_, err = rs.Send(t.Context(), alertTask(token, domain.SeverityWarning, 2))
	require.NoError(t, err)
	assert.Contains(t, fake.Messages()[1].Body, "не подтверждена")

	ch := domain.ContactChannel{ID: uuid.New()}
	require.NoError(t, rs.SendCode(t.Context(), ch, token, "123456"))
	code := fake.WaitMessage(t, token, push.TypeChannelVerification, 0)
	assert.Equal(t, "123456", code.Data["code"])
	assert.Equal(t, ch.ID.String(), code.Data["channelId"])
	assert.Empty(t, code.Title, "код — без уведомления")
	assert.Equal(t, "900s", code.TTL)
}

// 10d/10, tokenLifecycle (RuStore Push): NOT_FOUND — токен
// недействителен, канал отзывается без повтора; 429 и 5xx — повтор;
// INVALID_ARGUMENT и отказ сервисного токена — окончательный отказ без
// отзыва канала. Причина в журнале — провайдер и статус, без токена.
func TestRuStore_ErrorMapping(t *testing.T) {
	t.Parallel()
	rs, fake := newRuStore(t)
	cases := []struct {
		token           string
		fail            testkit.PushFailure
		permanent, gone bool
		reason          string
	}{
		{"gone-token-0001", testkit.PushFailure{HTTP: 404, Status: "NOT_FOUND"}, true, true, "RuStore 404 NOT_FOUND"},
		{"busy-token-0002", testkit.PushFailure{HTTP: 429, Status: "TOO_MANY_REQUESTS"}, false, false, "RuStore 429 TOO_MANY_REQUESTS"},
		{"down-token-0003", testkit.PushFailure{HTTP: 503, Status: "UNAVAILABLE"}, false, false, "RuStore 503 UNAVAILABLE"},
		{"bad--token-0004", testkit.PushFailure{HTTP: 400, Status: "INVALID_ARGUMENT"}, true, false, "RuStore 400 INVALID_ARGUMENT"},
	}
	for _, c := range cases {
		fake.Fail(c.token, c.fail)
		_, err := rs.Send(t.Context(), alertTask(c.token, domain.SeverityCritical, 0))
		var se *delivery.SendError
		require.ErrorAs(t, err, &se, c.token)
		assert.Equal(t, c.permanent, se.Permanent, c.token)
		assert.Equal(t, c.gone, se.ChannelGone, c.token)
		assert.Equal(t, c.reason, se.Reason)
		assert.NotContains(t, se.Reason, c.token)
	}

	wrong, err := push.NewRuStore(config.RuStorePush{ProjectID: fake.ProjectID, ServiceToken: "wrong", BaseURL: fake.URL}, nil)
	require.NoError(t, err)
	_, err = wrong.Send(t.Context(), alertTask("any-token-0005", domain.SeverityInfo, 0))
	var se *delivery.SendError
	require.ErrorAs(t, err, &se)
	assert.True(t, se.Permanent)
	assert.False(t, se.ChannelGone, "отказ сервисного токена — дефект конфигурации, а не устройства")

	_, err = push.NewRuStore(config.RuStorePush{BaseURL: fake.URL}, nil)
	assert.ErrorIs(t, err, push.ErrRuStoreNotConfigured)
}

// FR-27a (FCM HTTP v1, R2.7.3): токен доступа — JWT сервисного аккаунта
// (поддельный сервер проверяет подпись, издателя, область и аудиторию) и
// переиспользуется до истечения; приоритет Android — HIGH у критической
// тревоги и кода, NORMAL у остальных; идентификатор сообщения — в
// квитанции.
func TestFCM_SendAndCode(t *testing.T) {
	t.Parallel()
	f, fake := newFCM(t)
	token := "fcm-token-abcdefghijkl"
	receipt, err := f.Send(t.Context(), alertTask(token, domain.SeverityCritical, 0))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(receipt.ProviderMessageID, "projects/"+fake.ProjectID+"/messages/"))
	m := fake.WaitMessage(t, token, push.TypeAlert, 0)
	assert.Equal(t, "HIGH", m.Priority)
	assert.Equal(t, push.AndroidChannelID, m.ChannelID)
	assert.NotContains(t, m.Raw, "1400")

	_, err = f.Send(t.Context(), alertTask(token, domain.SeverityInfo, 1))
	require.NoError(t, err)
	assert.Equal(t, "NORMAL", fake.Messages()[1].Priority)
	require.NoError(t, f.SendCode(t.Context(), domain.ContactChannel{ID: uuid.New()}, token, "654321"))
	code := fake.WaitMessage(t, token, push.TypeChannelVerification, 0)
	assert.Equal(t, "HIGH", code.Priority)
	assert.Empty(t, code.Body)
	assert.Equal(t, 1, fake.TokenRequests(), "токен доступа переиспользуется")
	assert.Equal(t, "FCM …ijkl", f.Mask(token))
}

// 10d/10, tokenLifecycle (FCM): UNREGISTERED и SENDER_ID_MISMATCH —
// токен недействителен (отзыв канала); QUOTA_EXCEEDED и UNAVAILABLE —
// повтор; INVALID_ARGUMENT и THIRD_PARTY_AUTH_ERROR — окончательный отказ
// без отзыва. Неверный ключ сервисного аккаунта отвергается при сборке
// провайдера, отвергнутый сервером выдачи — окончательный отказ.
func TestFCM_ErrorMapping(t *testing.T) {
	t.Parallel()
	f, fake := newFCM(t)
	cases := []struct {
		token           string
		fail            testkit.PushFailure
		permanent, gone bool
	}{
		{"t-unregistered", testkit.PushFailure{HTTP: 404, Status: "NOT_FOUND", FCMCode: "UNREGISTERED"}, true, true},
		{"t-mismatch-001", testkit.PushFailure{HTTP: 403, Status: "PERMISSION_DENIED", FCMCode: "SENDER_ID_MISMATCH"}, true, true},
		{"t-quota-00001", testkit.PushFailure{HTTP: 429, Status: "RESOURCE_EXHAUSTED", FCMCode: "QUOTA_EXCEEDED"}, false, false},
		{"t-unavailable", testkit.PushFailure{HTTP: 503, Status: "UNAVAILABLE", FCMCode: "UNAVAILABLE"}, false, false},
		{"t-invalid-arg", testkit.PushFailure{HTTP: 400, Status: "INVALID_ARGUMENT", FCMCode: "INVALID_ARGUMENT"}, true, false},
		{"t-apns-auth-1", testkit.PushFailure{HTTP: 401, Status: "UNAUTHENTICATED", FCMCode: "THIRD_PARTY_AUTH_ERROR"}, true, false},
	}
	for _, c := range cases {
		fake.Fail(c.token, c.fail)
		_, err := f.Send(t.Context(), alertTask(c.token, domain.SeverityCritical, 0))
		var se *delivery.SendError
		require.ErrorAs(t, err, &se, c.token)
		assert.Equal(t, c.permanent, se.Permanent, c.token)
		assert.Equal(t, c.gone, se.ChannelGone, c.token)
		assert.Equal(t, "FCM "+strconv.Itoa(c.fail.HTTP)+" "+c.fail.FCMCode, se.Reason)
	}

	for _, bad := range []string{"not json", `{"type":"authorized_user"}`, `{"project_id":"p","client_email":"e"}`,
		`{"project_id":"p","client_email":"e","private_key":"x","token_uri":"https://t"}`} {
		_, err := push.NewFCM(config.FCM{ServiceAccount: config.Secret(bad), BaseURL: fake.URL}, nil)
		assert.Error(t, err, bad)
	}
	_, err := push.NewFCM(config.FCM{BaseURL: fake.URL}, nil)
	assert.ErrorIs(t, err, push.ErrFCMNotConfigured)

	// Ключ, которого сервер выдачи не знает (чужой аккаунт), —
	// окончательный отказ: повтор не поможет.
	other := testkit.NewFCMPush(t)
	foreign := strings.Replace(other.ServiceAccount, other.URL, fake.URL, 1)
	g, err := push.NewFCM(config.FCM{ServiceAccount: config.Secret(foreign), BaseURL: fake.URL}, nil)
	require.NoError(t, err)
	_, err = g.Send(t.Context(), alertTask("t-any-0000001", domain.SeverityInfo, 0))
	var se *delivery.SendError
	require.ErrorAs(t, err, &se)
	assert.True(t, se.Permanent)
	assert.False(t, se.ChannelGone)
}

// 10d/10, Dispatcher: задание уходит адаптеру провайдера канала записи;
// провайдер, выключенный конфигурацией, — окончательный отказ (доставка
// переключится на резервный канал); задание без провайдера — Web Push.
func TestDispatcher_RoutesByProvider(t *testing.T) {
	t.Parallel()
	rs, rsFake := newRuStore(t)
	web := &recordingSender{}
	d := push.NewDispatcher(map[domain.PushProvider]delivery.Sender{domain.PushRuStore: rs, domain.PushWebPush: web,
		domain.PushFCM: nil})
	assert.ElementsMatch(t, []domain.PushProvider{domain.PushRuStore, domain.PushWebPush}, d.Providers())

	task := alertTask("rs-dispatch-0001", domain.SeverityCritical, 0)
	task.PushProvider = domain.PushRuStore
	_, err := d.Send(t.Context(), task)
	require.NoError(t, err)
	rsFake.WaitMessage(t, task.To, push.TypeAlert, 0)

	task.PushProvider = ""
	_, err = d.Send(t.Context(), task)
	require.NoError(t, err)
	assert.Equal(t, 1, web.calls)

	task.PushProvider = domain.PushFCM
	_, err = d.Send(t.Context(), task)
	var se *delivery.SendError
	require.ErrorAs(t, err, &se)
	assert.True(t, se.Permanent)
	assert.False(t, se.ChannelGone)
}

type recordingSender struct{ calls int }

func (r *recordingSender) Send(context.Context, delivery.Task) (delivery.Receipt, error) {
	r.calls++
	return delivery.Receipt{}, nil
}
