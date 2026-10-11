package push_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/push"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/config"
)

// Пара ключей проверяется при запуске: пусто — канал выключен; закрытый
// не base64url или не P-256, публичный не от этого закрытого — отказ
// запуска, а не отказ первой доставки.
func TestNew_KeyPair(t *testing.T) {
	t.Parallel()
	_, err := push.New(config.WebPush{}, push.Config{})
	require.ErrorIs(t, err, push.ErrNotConfigured)
	_, err = push.New(vapidConfig(), push.Config{})
	require.NoError(t, err)
	for name, cfg := range map[string]config.WebPush{
		"закрытый не base64url": {VAPIDPublicKey: testVAPIDPublic, VAPIDPrivateKey: "не ключ", Subject: "mailto:x@y"},
		"закрытый не P-256":     {VAPIDPublicKey: testVAPIDPublic, VAPIDPrivateKey: "AAAA", Subject: "mailto:x@y"},
		"чужой публичный": {VAPIDPublicKey: strings.Replace(testVAPIDPublic, "BIYS", "BIYT", 1),
			VAPIDPrivateKey: testVAPIDPrivate, Subject: "mailto:x@y"},
	} {
		_, err := push.New(cfg, push.Config{})
		require.Error(t, err, name)
	}
}

// Подписка проверяется до сохранения (SSRF): адрес службы push — https на
// узле из перечня служб браузеров, порт 443, без учётных данных; ключи —
// точка P-256 и 16 байт. Каноническая форма — без expirationTime; дубликат
// ищется по адресу службы, маска — узел и хвост пути.
func TestNormalize(t *testing.T) {
	t.Parallel()
	s := newService(t)
	wp, err := push.New(vapidConfig(), push.Config{})
	require.NoError(t, err)
	keys := func(endpoint string) string {
		sub := s.subscription("/x")
		return strings.Replace(sub, s.srv.URL+"/x", endpoint, 1)
	}
	ok, err := wp.Normalize(keys("https://fcm.googleapis.com/fcm/send/abc:def-1234"))
	require.NoError(t, err)
	assert.NotContains(t, ok, "expirationTime")
	assert.Equal(t, "https://fcm.googleapis.com/fcm/send/abc:def-1234", wp.DedupKey(ok))
	assert.Equal(t, "fcm.googleapis.com/…1234", wp.Mask(ok))
	_, err = wp.Normalize(keys("https://web.push.apple.com/QGuQyavXutnMH"))
	require.NoError(t, err, "поддомен службы из перечня")

	for name, address := range map[string]string{
		"не JSON":            "token-123",
		"http":               keys("http://fcm.googleapis.com/fcm/send/1"),
		"чужой узел":         keys("https://evil.example/fcm.googleapis.com"),
		"внутренний адрес":   keys("https://10.0.0.1/send"),
		"похожий узел":       keys("https://fcm.googleapis.com.evil.example/send"),
		"нестандартный порт": keys("https://fcm.googleapis.com:8443/send"),
		"учётные данные":     keys("https://user:pass@fcm.googleapis.com/send"),
		"ключ не точка":      strings.Replace(keys("https://fcm.googleapis.com/send/1"), `"p256dh":"`, `"p256dh":"AAAA`, 1),
		"auth не 16 байт":    strings.Replace(keys("https://fcm.googleapis.com/send/1"), `"auth":"`, `"auth":"AAAA`, 1),
		"слишком длинная":    keys("https://fcm.googleapis.com/send/" + strings.Repeat("a", 3000)),
	} {
		_, err := wp.Normalize(address)
		assert.Error(t, err, name)
	}
}

// US-903, NFR-COMPL-2: оповещение о тревоге уходит службе push
// зашифрованным (RFC 8291, aes128gcm) — в теле нет ни идентификатора
// тревоги, ни текста открытым видом; расшифровывается ключами подписки
// браузера; в нагрузке — только тип, идентификатор тревоги, номер
// напоминания и нейтральный текст, без устройства, площадки и значения
// показания; нагрузка дополнена до полной записи 4096 байт (объём не
// выдаёт содержание). Запрос подписан VAPID (RFC 8292): aud — источник
// службы, sub — контакт оператора. Критическая тревога — Urgency high,
// срок хранения — час.
func TestSend_US903_MinimalEncryptedPayload(t *testing.T) {
	t.Parallel()
	s := newService(t)
	wp := s.adapter(t)
	normalized, err := wp.Normalize(s.subscription("/sub/abcd"))
	require.NoError(t, err)
	alert := domain.AlertRef{AlertID: uuid.New(), TenantID: uuid.New(), DeviceID: uuid.New(), SiteID: uuid.New(),
		Kind: domain.AlertKindThresholdBreach, Severity: domain.SeverityCritical, Metric: domain.MetricCO2PPM,
		Value: 1834, Threshold: 1000, TriggeredAt: time.Now()}

	receipt, err := wp.Send(t.Context(), delivery.Task{DeliveryID: uuid.New(), To: normalized, Alert: alert})
	require.NoError(t, err)
	assert.Equal(t, "https://push.example/m/1", receipt.ProviderMessageID, "Location службы push")

	got := s.last(t)
	assert.Equal(t, "aes128gcm", got.header.Get("Content-Encoding"))
	assert.Equal(t, "3600", got.header.Get("TTL"))
	assert.Equal(t, "high", got.header.Get("Urgency"))
	assert.NotContains(t, string(got.body), alert.AlertID.String(), "нагрузка зашифрована")
	plain, rs := s.decrypt(t, got.body)
	assert.Equal(t, uint32(4096), rs)
	assert.Len(t, got.body, 4096, "запись дополнена до полного размера: объём не зависит от содержания")
	var msg map[string]any
	require.NoError(t, json.Unmarshal(plain, &msg))
	assert.Equal(t, map[string]any{"type": "alert", "alertId": alert.AlertID.String(), "repeatIndex": float64(0),
		"title": "Alveola", "body": "Сработала тревога. Откройте Alveola, чтобы посмотреть подробности."}, msg)
	for _, secret := range []string{alert.DeviceID.String(), alert.SiteID.String(), alert.TenantID.String(), "1834"} {
		assert.NotContains(t, string(plain), secret, "персональных данных и показаний в нагрузке нет")
	}
	claims := verifyVAPID(t, got.header.Get("Authorization"))
	assert.Equal(t, s.srv.URL, claims["aud"])
	assert.Equal(t, "mailto:ops@alveola.test", claims["sub"])

	alert.Severity, alert.RepeatIndex = domain.SeverityWarning, 2
	_, err = wp.Send(t.Context(), delivery.Task{DeliveryID: uuid.New(), To: normalized, Alert: alert})
	require.NoError(t, err)
	assert.Equal(t, "normal", s.last(t).header.Get("Urgency"))
	plain, _ = s.decrypt(t, s.last(t).body)
	assert.Contains(t, string(plain), `"repeatIndex":2`)
}

// Код подтверждения подписки (10d/13, ownershipRule) — тем же
// шифрованным сообщением: тип, канал и код; срок хранения — срок кода.
func TestSendCode(t *testing.T) {
	t.Parallel()
	s := newService(t)
	wp := s.adapter(t)
	normalized, err := wp.Normalize(s.subscription("/sub/code"))
	require.NoError(t, err)
	ch := domain.ContactChannel{ID: uuid.New(), Channel: domain.ChannelPush, PushProvider: domain.PushWebPush}
	require.NoError(t, wp.SendCode(t.Context(), ch, normalized, "123456"))
	got := s.last(t)
	assert.Equal(t, "900", got.header.Get("TTL"))
	plain, _ := s.decrypt(t, got.body)
	assert.JSONEq(t, `{"type":"channel_verification","channelId":"`+ch.ID.String()+`","code":"123456"}`, string(plain))
}

// Ответ службы push (RFC 8030, раздел 6): 404 и 410 — подписка отменена
// браузером: окончательный отказ с признаком «адреса больше нет»
// (канал отзывается); 400, 403, 413 — окончательный; 429 и 5xx —
// транзиентный, задание повторится.
func TestSend_ResponseMapping(t *testing.T) {
	t.Parallel()
	s := newService(t)
	wp := s.adapter(t)
	normalized, err := wp.Normalize(s.subscription("/sub/map"))
	require.NoError(t, err)
	task := delivery.Task{DeliveryID: uuid.New(), To: normalized, Alert: domain.AlertRef{AlertID: uuid.New()}}
	for code, want := range map[int]delivery.SendError{
		http.StatusGone:                  {Reason: "push 410", Permanent: true, ChannelGone: true},
		http.StatusNotFound:              {Reason: "push 404", Permanent: true, ChannelGone: true},
		http.StatusRequestEntityTooLarge: {Reason: "push 413", Permanent: true},
		http.StatusForbidden:             {Reason: "push 403", Permanent: true},
		http.StatusTooManyRequests:       {Reason: "push 429"},
		http.StatusServiceUnavailable:    {Reason: "push 503"},
	} {
		s.setStatus(code)
		_, err := wp.Send(t.Context(), task)
		var se *delivery.SendError
		require.True(t, errors.As(err, &se), "%d: %v", code, err)
		assert.Equal(t, want.Reason, se.Reason)
		assert.Equal(t, want.Permanent, se.Permanent, code)
		assert.Equal(t, want.ChannelGone, se.ChannelGone, code)
	}
}
