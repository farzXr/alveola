package push

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"

	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/config"
)

// FCM — провайдер Firebase Cloud Messaging HTTP v1 (R2.7.3; FR-27a;
// 10d/10, FCMProvider): push приложению Android с сервисами Google.
// РЕЗЕРВНЫЙ к RuStore Push: трансграничная передача (08, раздел 5.7) —
// токен и текст уведомления видит Google, поэтому текст нейтральный, а в
// данных только идентификатор тревоги.
//
// API — POST {base}/v1/projects/{project_id}/messages:send с токеном
// доступа OAuth 2.0 сервисного аккаунта (JWT RS256 по RFC 7523, область
// https://www.googleapis.com/auth/firebase.messaging; токен живёт час и
// переиспользуется до истечения). Отказ — {"error":{"code","message",
// "status","details":[{"@type":"…FcmError","errorCode"}]}}
// (https://firebase.google.com/docs/reference/fcm/rest/v1/ErrorCode).
type FCM struct {
	endpoint string
	tokens   oauth2.TokenSource
	client   *http.Client
}

var (
	_ channels.Provider = (*FCM)(nil)
	_ delivery.Sender   = (*FCM)(nil)
)

// ErrFCMNotConfigured — ключ сервисного аккаунта не задан: провайдер
// выключен.
var ErrFCMNotConfigured = errors.New("push: ключ сервисного аккаунта FCM не задан")

// fcmLabel — название провайдера в маске канала и причинах отказа.
const fcmLabel = "FCM"

// FCMScope — область токена доступа сервисного аккаунта.
const FCMScope = "https://www.googleapis.com/auth/firebase.messaging"

// ServiceAccount — поля ключа сервисного аккаунта Google (JSON из
// консоли), нужные отправителю.
type ServiceAccount struct {
	Type         string `json:"type"`
	ProjectID    string `json:"project_id"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
	TokenURI     string `json:"token_uri"`
}

// NewFCM — провайдер по разделу fcm; client nil — свой. Ключ сервисного
// аккаунта проверяется при запуске (поля, закрытый ключ разбирается
// первым запросом токена — библиотекой oauth2/jwt): неверный ключ
// обнаруживается при старте, а не в момент тревоги.
func NewFCM(cfg config.FCM, client *http.Client) (*FCM, error) {
	raw := cfg.ServiceAccount.Reveal()
	if raw == "" {
		return nil, ErrFCMNotConfigured
	}
	var sa ServiceAccount
	if err := json.Unmarshal([]byte(raw), &sa); err != nil {
		return nil, errors.New("fcm.service_account: не JSON ключа сервисного аккаунта")
	}
	switch {
	case sa.Type != "" && sa.Type != "service_account":
		return nil, errors.New("fcm.service_account: ожидается ключ типа service_account")
	case sa.ProjectID == "" || sa.ClientEmail == "" || sa.PrivateKey == "" || sa.TokenURI == "":
		return nil, errors.New("fcm.service_account: нужны project_id, client_email, private_key и token_uri")
	case !strings.Contains(sa.PrivateKey, "PRIVATE KEY"):
		return nil, errors.New("fcm.service_account: private_key — не ключ PEM")
	}
	if u, err := url.Parse(sa.TokenURI); err != nil || u.Host == "" {
		return nil, errors.New("fcm.service_account: token_uri — не адрес")
	}
	if client == nil {
		client = newHTTPClient()
	}
	jc := &jwt.Config{
		Email:        sa.ClientEmail,
		PrivateKey:   []byte(sa.PrivateKey),
		PrivateKeyID: sa.PrivateKeyID,
		Scopes:       []string{FCMScope},
		TokenURL:     sa.TokenURI,
	}
	// Контекст источника токенов живёт столько же, сколько провайдер: он
	// несёт только HTTP-клиент запросов токена, отмены у него нет.
	tokens := jc.TokenSource(context.WithValue(context.Background(), oauth2.HTTPClient, client))
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/v1/projects/" + url.PathEscape(sa.ProjectID) + "/messages:send"
	return &FCM{endpoint: endpoint, tokens: tokens, client: client}, nil
}

// Normalize — токен устройства (NormalizeToken).
func (f *FCM) Normalize(address string) (string, error) { return NormalizeToken(address) }

// DedupKey — токен целиком.
func (f *FCM) DedupKey(normalized string) string { return normalized }

// Mask — «FCM …abcd».
func (f *FCM) Mask(normalized string) string { return MaskToken(fcmLabel, normalized) }

// Сообщение FCM HTTP v1 (только используемые поля).
type (
	fcmRequest struct {
		Message fcmMessage `json:"message"`
	}
	fcmMessage struct {
		Token        string            `json:"token"`
		Data         map[string]string `json:"data,omitempty"`
		Notification *fcmNotification  `json:"notification,omitempty"`
		Android      *fcmAndroid       `json:"android,omitempty"`
	}
	fcmNotification struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	fcmAndroid struct {
		// Priority — HIGH будит устройство в режиме Doze (критическая
		// тревога и код подтверждения), NORMAL — нет.
		Priority     string                  `json:"priority,omitempty"`
		TTL          string                  `json:"ttl,omitempty"`
		Notification *fcmAndroidNotification `json:"notification,omitempty"`
	}
	fcmAndroidNotification struct {
		ChannelID string `json:"channel_id,omitempty"`
	}
	fcmResponse struct {
		// Name — «projects/{p}/messages/{id}»: идентификатор сообщения.
		Name string `json:"name"`
	}
)

// SendCode отправляет код подтверждения канала c сообщением без
// уведомления, с высоким приоритетом: приложение ждёт его на экране
// подключения.
func (f *FCM) SendCode(ctx context.Context, c domain.ContactChannel, normalized, code string) error {
	_, err := f.post(ctx, fcmMessage{Token: normalized, Data: codeData(c, code),
		Android: &fcmAndroid{Priority: "HIGH", TTL: ttl(codeTTL)}})
	return err
}

// Send отправляет оповещение о тревоге (delivery.Sender). Приоритет
// Android — HIGH у критической тревоги, NORMAL у остальных.
func (f *FCM) Send(ctx context.Context, t delivery.Task) (delivery.Receipt, error) {
	priority := "NORMAL"
	if t.Alert.Severity == domain.SeverityCritical {
		priority = "HIGH"
	}
	id, err := f.post(ctx, fcmMessage{
		Token:        t.To,
		Data:         alertData(t),
		Notification: &fcmNotification{Title: alertTitle, Body: alertText(t)},
		Android: &fcmAndroid{Priority: priority, TTL: ttl(alertTTL),
			Notification: &fcmAndroidNotification{ChannelID: AndroidChannelID}},
	})
	return delivery.Receipt{ProviderMessageID: id}, err
}

// post передаёт сообщение m и возвращает его идентификатор у FCM.
// Отказы: UNREGISTERED (404) и SENDER_ID_MISMATCH (403) — токен
// недействителен для этого проекта: канал отзывается (10d/10,
// tokenLifecycle); QUOTA_EXCEEDED, UNAVAILABLE, INTERNAL (429, 5xx) —
// повтор; INVALID_ARGUMENT, THIRD_PARTY_AUTH_ERROR и прочие —
// окончательный отказ без отзыва. Отказ выдачи токена доступа: 4xx —
// ключ отвергнут (окончательный), иначе — повтор.
func (f *FCM) post(ctx context.Context, m fcmMessage) (string, error) {
	tok, err := f.tokens.Token()
	if err != nil {
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.Response != nil && re.Response.StatusCode >= 400 && re.Response.StatusCode < 500 {
			return "", &delivery.SendError{Reason: "FCM токен доступа отвергнут", Permanent: true, Err: err}
		}
		return "", &delivery.SendError{Reason: "FCM токен доступа", Err: err}
	}
	body, pe, err := postJSON(ctx, f.client, f.endpoint, tok.AccessToken, fcmRequest{Message: m}, fcmLabel)
	if err != nil {
		return "", err
	}
	if pe != nil {
		gone := pe.FCMCode == "UNREGISTERED" || pe.FCMCode == "SENDER_ID_MISMATCH" ||
			(pe.FCMCode == "" && pe.HTTP == http.StatusNotFound)
		return "", pe.sendError(fcmLabel, gone)
	}
	var resp fcmResponse
	_ = json.Unmarshal(body, &resp) //nolint:errcheck // идентификатор сообщения — для журнала, без него доставка состоялась
	return resp.Name, nil
}
