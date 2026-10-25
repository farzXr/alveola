package push

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/config"
)

// RuStore — провайдер RuStore Push (R2.7.3; FR-27a, US-606; 10d/10,
// RuStoreProvider): push приложению Android через магазин RuStore —
// единственный канал push без трансграничной передачи (08, раздел 5.7:
// приоритет 0). Способ доставки контактного канала (channels.Provider)
// и отправитель оповещений (delivery.Sender).
//
// API — POST {base}/v1/projects/{project_id}/messages:send с сервисным
// токеном проекта: тело {"message":{"token","data","notification",
// "android"}}, успех — 200 и пустой объект, отказ —
// {"error":{"code","message","status"}}
// (https://www.rustore.ru/help/sdk/push-notifications/send-push-notifications).
type RuStore struct {
	endpoint string
	token    string
	client   *http.Client
}

var (
	_ channels.Provider = (*RuStore)(nil)
	_ delivery.Sender   = (*RuStore)(nil)
)

// ErrRuStoreNotConfigured — проект RuStore Push не задан: провайдер
// выключен.
var ErrRuStoreNotConfigured = errors.New("push: проект RuStore Push не задан")

// rustoreLabel — название провайдера в маске канала и причинах отказа.
const rustoreLabel = "RuStore"

// NewRuStore — провайдер по разделу rustore_push; client nil — свой, с
// пределом времени и без перехода по перенаправлениям.
func NewRuStore(cfg config.RuStorePush, client *http.Client) (*RuStore, error) {
	if cfg.ProjectID == "" {
		return nil, ErrRuStoreNotConfigured
	}
	if client == nil {
		client = newHTTPClient()
	}
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/v1/projects/" + url.PathEscape(cfg.ProjectID) + "/messages:send"
	return &RuStore{endpoint: endpoint, token: cfg.ServiceToken.Reveal(), client: client}, nil
}

// Normalize — токен устройства (NormalizeToken).
func (r *RuStore) Normalize(address string) (string, error) { return NormalizeToken(address) }

// DedupKey — токен целиком: он и есть идентификатор экземпляра приложения.
func (r *RuStore) DedupKey(normalized string) string { return normalized }

// Mask — «RuStore …abcd».
func (r *RuStore) Mask(normalized string) string { return MaskToken(rustoreLabel, normalized) }

// Сообщение RuStore Push (только используемые поля).
type (
	rustoreRequest struct {
		Message rustoreMessage `json:"message"`
	}
	rustoreMessage struct {
		Token        string               `json:"token"`
		Data         map[string]string    `json:"data,omitempty"`
		Notification *rustoreNotification `json:"notification,omitempty"`
		Android      *rustoreAndroid      `json:"android,omitempty"`
	}
	rustoreNotification struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	rustoreAndroid struct {
		// TTL — «3600s»: формат длительности google.protobuf.Duration.
		TTL          string                      `json:"ttl,omitempty"`
		Notification *rustoreAndroidNotification `json:"notification,omitempty"`
	}
	rustoreAndroidNotification struct {
		ChannelID string `json:"channel_id,omitempty"`
	}
)

// SendCode отправляет код подтверждения канала c сообщением без
// уведомления (codeData); срок — пока действует код.
func (r *RuStore) SendCode(ctx context.Context, c domain.ContactChannel, normalized, code string) error {
	return r.post(ctx, rustoreMessage{Token: normalized, Data: codeData(c, code),
		Android: &rustoreAndroid{TTL: ttl(codeTTL)}})
}

// Send отправляет оповещение о тревоге (delivery.Sender): нейтральное
// уведомление в канале «Тревоги» и данные для перехода к тревоге.
// Идентификатора сообщения RuStore Push не возвращает: квитанция пуста.
func (r *RuStore) Send(ctx context.Context, t delivery.Task) (delivery.Receipt, error) {
	err := r.post(ctx, rustoreMessage{
		Token:        t.To,
		Data:         alertData(t),
		Notification: &rustoreNotification{Title: alertTitle, Body: alertText(t)},
		Android: &rustoreAndroid{TTL: ttl(alertTTL),
			Notification: &rustoreAndroidNotification{ChannelID: AndroidChannelID}},
	})
	return delivery.Receipt{}, err
}

// post передаёт сообщение m. Отказы: NOT_FOUND (404) — токен устарел или
// приложение удалено: канал отзывается (10d/10, tokenLifecycle);
// TOO_MANY_REQUESTS, INTERNAL, UNAVAILABLE (429, 5xx) — повтор;
// INVALID_ARGUMENT, PERMISSION_DENIED и прочие — окончательный отказ без
// отзыва: неверный запрос или сервисный токен — дефект конфигурации, а
// не устройства, и отзывать из-за него каналы всех пользователей нельзя.
func (r *RuStore) post(ctx context.Context, m rustoreMessage) error {
	_, pe, err := postJSON(ctx, r.client, r.endpoint, r.token, rustoreRequest{Message: m}, rustoreLabel)
	if err != nil || pe == nil {
		return err
	}
	return pe.sendError(rustoreLabel, pe.HTTP == http.StatusNotFound || pe.Status == "NOT_FOUND")
}

// ttl — длительность в формате google.protobuf.Duration («3600s»).
func ttl(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) + "s" }
