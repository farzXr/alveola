// Package push — канал доставки «push» (C4 L4 10d/10-push-adapters.puml;
// FR-27a, US-903): на R0 — провайдер Web Push (RFC 8030) для веб-клиента
// и PWA, аутентификация сервера приложения — VAPID (RFC 8292),
// шифрование полезной нагрузки — RFC 8291 (aes128gcm).
//
// Web Push — канал С трансграничной передачей (NFR-COMPL-2; 13a, раздел
// 9.5): сообщение уходит на адрес службы push браузера (FCM у Chrome,
// служба Mozilla у Firefox, Apple у Safari), и VAPID лишь подтверждает
// отправителя. Поэтому:
//
//   - за пределы РФ уходит только псевдонимный идентификатор подписки
//     (адрес службы push) и зашифрованная нагрузка, в которой нет
//     персональных данных и значений показаний: тип сообщения,
//     идентификатор тревоги и нейтральный текст (08, раздел 5.7, меры
//     минимизации 1–2); содержательные сведения приложение получает
//     авторизованным запросом к API;
//   - нагрузка дополняется до полной записи (4096 байт): по объёму
//     сообщения посредник не отличает тревогу от кода подтверждения;
//   - push — дополнительный канал: гарантированный — почта (решение
//     Р-6), письмо уходит в любом случае.
//
// Библиотека — github.com/SherClockHolmes/webpush-go v1.4.0 (MIT):
// реализация RFC 8291 с дополнением до размера записи и JWT VAPID; её
// зависимости — golang-jwt/jwt/v5 и golang.org/x/crypto — в графе модулей
// уже новее версий с известными уязвимостями (v5.3.1, v0.57.0; make vuln).
package push

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/config"
)

// DefaultAllowedHosts — службы push браузеров, на адреса которых сервер
// отправляет сообщения: адрес подписки задаёт клиент, и без перечня
// сервер приложения стал бы рассыльщиком POST-запросов на произвольные
// адреса, в том числе внутренние (SSRF). Совпадение — по окончанию имени
// узла, порт — только 443.
var DefaultAllowedHosts = []string{
	"fcm.googleapis.com",        // Chrome, Edge, Android-PWA
	"push.services.mozilla.com", // Firefox
	"push.apple.com",            // Safari, iOS-PWA (web.push.apple.com)
	"notify.windows.com",        // Edge на Windows (WNS)
}

// Параметры сообщений.
const (
	// alertTTL — сколько служба push хранит сообщение о тревоге для
	// выключенного устройства: дольше часа уведомление о тревоге
	// бесполезно, а письмо уже ушло.
	alertTTL = time.Hour
	// codeTTL — сообщение с кодом подтверждения живёт, пока действует код.
	codeTTL = 15 * time.Minute
	// requestTimeout — запрос к службе push целиком.
	requestTimeout = 10 * time.Second
	// maxAddressLen — предел длины подписки: адрес службы и два ключа.
	maxAddressLen = 2048
)

// Config — параметры адаптера.
type Config struct {
	// AllowedHosts — службы push; пусто — DefaultAllowedHosts. Элемент с
	// портом («127.0.0.1:8443») совпадает только точно — для тестов.
	AllowedHosts []string
	// HTTPClient — клиент запросов к службам push; nil — свой, с пределом
	// времени и без перехода по перенаправлениям.
	HTTPClient *http.Client
}

// WebPush — провайдер Web Push: способ доставки контактного канала
// (channels.Provider: проверка подписки, маска, код подтверждения) и
// отправитель оповещений (delivery.Sender).
type WebPush struct {
	cfg     config.WebPush
	allowed []string
	client  *http.Client
}

var (
	_ channels.Provider = (*WebPush)(nil)
	_ delivery.Sender   = (*WebPush)(nil)
)

// ErrNotConfigured — ключи VAPID не заданы: канал push выключен.
var ErrNotConfigured = errors.New("push: ключи VAPID не заданы")

// New — провайдер по разделу webpush. Пара ключей проверяется при
// запуске: публичный ключ обязан соответствовать закрытому — иначе
// браузер, подписанный публичным, отвергал бы каждое сообщение, и отказ
// обнаруживался бы в момент тревоги.
func New(cfg config.WebPush, o Config) (*WebPush, error) {
	if cfg.VAPIDPublicKey == "" {
		return nil, ErrNotConfigured
	}
	priv, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(cfg.VAPIDPrivateKey.Reveal(), "="))
	if err != nil {
		return nil, errors.New("webpush.vapid_private_key: не base64url")
	}
	key, err := ecdh.P256().NewPrivateKey(priv)
	if err != nil {
		return nil, errors.New("webpush.vapid_private_key: не закрытый ключ P-256")
	}
	pub, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(cfg.VAPIDPublicKey, "="))
	if err != nil || !bytes.Equal(pub, key.PublicKey().Bytes()) {
		return nil, errors.New("webpush.vapid_public_key: не соответствует закрытому ключу")
	}
	if len(o.AllowedHosts) == 0 {
		o.AllowedHosts = DefaultAllowedHosts
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{
			Timeout: requestTimeout,
			// Перенаправление увело бы запрос с проверенного узла.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &WebPush{cfg: cfg, allowed: o.AllowedHosts, client: o.HTTPClient}, nil
}

// subscription — подписка браузера (PushSubscription.toJSON()): адрес
// службы push и ключи шифрования нагрузки. expirationTime и прочие поля
// не хранятся.
type subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// Normalize проверяет подписку address (JSON PushSubscription) и
// возвращает её в канонической форме: адрес службы push — https на
// узле из перечня, без учётных данных, порт 443; ключ p256dh — точка
// P-256 (65 байт), auth — 16 байт.
func (w *WebPush) Normalize(address string) (string, error) {
	if len(address) > maxAddressLen {
		return "", errors.New("подписка длиннее допустимого")
	}
	var s subscription
	if err := json.Unmarshal([]byte(address), &s); err != nil {
		return "", errors.New("подписка — не JSON PushSubscription")
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || !w.allowedHost(u) {
		return "", errors.New("адрес службы push не из перечня поддерживаемых")
	}
	p256dh, err := key(s.Keys.P256dh)
	if err != nil || len(p256dh) != 65 {
		return "", errors.New("ключ p256dh подписки — не точка P-256")
	}
	if _, err := ecdh.P256().NewPublicKey(p256dh); err != nil {
		return "", errors.New("ключ p256dh подписки — не точка P-256")
	}
	if auth, err := key(s.Keys.Auth); err != nil || len(auth) != 16 {
		return "", errors.New("секрет auth подписки — не 16 байт")
	}
	s.Keys.P256dh = base64.RawURLEncoding.EncodeToString(p256dh)
	auth, _ := key(s.Keys.Auth) //nolint:errcheck // проверено выше
	s.Keys.Auth = base64.RawURLEncoding.EncodeToString(auth)
	out, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// DedupKey — адрес службы push: он и есть идентификатор подписки; ключи
// шифрования браузер может сменить, не меняя подписки.
func (w *WebPush) DedupKey(normalized string) string {
	var s subscription
	_ = json.Unmarshal([]byte(normalized), &s) //nolint:errcheck // каноническая форма из Normalize
	return s.Endpoint
}

// Mask — узел службы push и последние четыре символа пути: по узлу
// пользователь отличает браузер, по хвосту — две подписки одного; сам
// идентификатор подписки не раскрывается.
func (w *WebPush) Mask(normalized string) string {
	u, err := url.Parse(w.DedupKey(normalized))
	if err != nil || u.Host == "" {
		return "***"
	}
	path := u.EscapedPath()
	if len(path) <= 4 {
		return u.Host + "/***"
	}
	return u.Host + "/…" + path[len(path)-4:]
}

// Сообщения — нагрузка push (JSON внутри шифротекста RFC 8291). Читает
// их сервис-воркер веб-клиента (R0.9.7).
type (
	verificationMessage struct {
		Type      string `json:"type"`
		ChannelID string `json:"channelId"`
		Code      string `json:"code"`
	}
	alertMessage struct {
		Type        string `json:"type"`
		AlertID     string `json:"alertId"`
		RepeatIndex int32  `json:"repeatIndex"`
		Title       string `json:"title"`
		Body        string `json:"body"`
	}
)

// Типы сообщений.
const (
	TypeChannelVerification = "channel_verification"
	TypeAlert               = "alert"
)

// SendCode отправляет код подтверждения подписки c (channels.Provider):
// сервис-воркер передаёт его странице, и та вызывает
// verifyContactChannel. Так подтверждается, что подписка рабочая и
// принадлежит этому браузеру (10d/13, ownershipRule).
func (w *WebPush) SendCode(ctx context.Context, c domain.ContactChannel, normalized, code string) error {
	payload, err := json.Marshal(verificationMessage{Type: TypeChannelVerification, ChannelID: c.ID.String(), Code: code})
	if err != nil {
		return err
	}
	_, err = w.send(ctx, normalized, payload, codeTTL, webpush.UrgencyHigh)
	return err
}

// Send отправляет оповещение о тревоге (delivery.Sender). В нагрузке —
// только идентификатор тревоги, номер напоминания и нейтральный текст:
// ни устройства, ни площадки, ни значения показания (NFR-COMPL-2).
// Срочность — high у критической тревоги, normal у остальных (RFC 8030,
// раздел 5.3: служба push бережёт батарею устройства).
func (w *WebPush) Send(ctx context.Context, t delivery.Task) (delivery.Receipt, error) {
	body := "Сработала тревога. Откройте Alveola, чтобы посмотреть подробности."
	if t.Alert.RepeatIndex > 0 {
		body = "Тревога всё ещё не подтверждена. Откройте Alveola."
	}
	payload, err := json.Marshal(alertMessage{Type: TypeAlert, AlertID: t.Alert.AlertID.String(),
		RepeatIndex: t.Alert.RepeatIndex, Title: "Alveola", Body: body})
	if err != nil {
		return delivery.Receipt{}, &delivery.SendError{Reason: "формирование push", Permanent: true, Err: err}
	}
	urgency := webpush.UrgencyNormal
	if t.Alert.Severity == domain.SeverityCritical {
		urgency = webpush.UrgencyHigh
	}
	id, err := w.send(ctx, t.To, payload, alertTTL, urgency)
	if err != nil {
		return delivery.Receipt{}, err
	}
	return delivery.Receipt{ProviderMessageID: id}, nil
}

// send шифрует payload для подписки normalized и передаёт службе push.
// Возвращает идентификатор сообщения у службы (заголовок Location).
// Ошибки — *delivery.SendError: подписка недействительна (404, 410) —
// окончательный отказ с признаком ChannelGone; запрос отвергнут (400,
// 401, 403, 413) — окончательный; 429, 5xx и сетевые — транзиентные.
func (w *WebPush) send(ctx context.Context, normalized string, payload []byte, ttl time.Duration,
	urgency webpush.Urgency) (string, error) {
	var s subscription
	if err := json.Unmarshal([]byte(normalized), &s); err != nil {
		return "", &delivery.SendError{Reason: "подписка не разбирается", Permanent: true, Err: err}
	}
	resp, err := webpush.SendNotificationWithContext(ctx, payload, &webpush.Subscription{
		Endpoint: s.Endpoint, Keys: webpush.Keys{P256dh: s.Keys.P256dh, Auth: s.Keys.Auth},
	}, &webpush.Options{
		HTTPClient: w.client,
		// Библиотека сама добавляет «mailto:» ко всему, что не https:.
		Subscriber:      strings.TrimPrefix(w.cfg.Subject, "mailto:"),
		TTL:             int(ttl.Seconds()),
		Urgency:         urgency,
		VAPIDPublicKey:  w.cfg.VAPIDPublicKey,
		VAPIDPrivateKey: w.cfg.VAPIDPrivateKey.Reveal(),
	})
	if err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) {
			return "", &delivery.SendError{Reason: "соединение со службой push", Err: err}
		}
		return "", &delivery.SendError{Reason: "запрос к службе push", Err: err}
	}
	defer resp.Body.Close()               //nolint:errcheck // тело ответа только вычитывается
	_, _ = io.Copy(io.Discard, resp.Body) //nolint:errcheck // соединение возвращается в пул
	reason := "push " + strconv.Itoa(resp.StatusCode)
	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		return resp.Header.Get("Location"), nil
	case code == http.StatusNotFound || code == http.StatusGone:
		return "", &delivery.SendError{Reason: reason, Permanent: true, ChannelGone: true,
			Err: errors.New("подписка недействительна")}
	case code == http.StatusTooManyRequests || code >= 500:
		return "", &delivery.SendError{Reason: reason, Err: errors.New("служба push временно отказала")}
	default:
		return "", &delivery.SendError{Reason: reason, Permanent: true, Err: fmt.Errorf("служба push отвергла запрос")}
	}
}

// allowedHost — узел адреса u из перечня служб push.
func (w *WebPush) allowedHost(u *url.URL) bool {
	host, port := u.Hostname(), u.Port()
	for _, a := range w.allowed {
		if strings.Contains(a, ":") {
			if u.Host == a {
				return true
			}
			continue
		}
		if (port == "" || port == "443") && (host == a || strings.HasSuffix(host, "."+a)) {
			return true
		}
	}
	return false
}

// key — ключ подписки в base64url (с дополнением или без).
func key(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}
