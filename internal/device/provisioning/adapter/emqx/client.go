// Package emqx — управление брокером при отзыве сертификата устройства
// (C4 L4 10f/04, BrokerControl; R1.1.5; FR-17a): запрет подключения по
// идентификатору клиента и разрыв активной сессии через HTTP API EMQX
// 5.8 (/api/v5, ключ API из bootstrap-файла брокера,
// deploy/emqx/api-keys.bootstrap).
//
// Принудительного обновления кэша списка отзыва (BrokerControl.
// RefreshCRLCache) у EMQX 5.8.9 нет — ни в HTTP API, ни в CLI; кэш
// обновляется по расписанию не чаще раза в минуту (deploy/emqx/emqx.conf).
// Поэтому окно до обновления закрывает запрет идентификатора клиента со
// сроком больше периода обновления: именно он, а не список, делает
// повторное подключение невозможным сразу (10f/05, refreshRule).
package emqx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Config — параметры клиента.
type Config struct {
	// URL — HTTP API брокера (порт панели 18083): http://emqx:18083.
	URL string
	// Key, Secret — ключ API (Basic-аутентификация API EMQX).
	Key, Secret string
	// Timeout — предел одного запроса; 0 — 5 с.
	Timeout time.Duration
}

// Client — клиент HTTP API EMQX.
type Client struct {
	base        string
	key, secret string
	http        *http.Client
}

// New возвращает клиент.
func New(cfg Config) (*Client, error) {
	if cfg.URL == "" || cfg.Key == "" || cfg.Secret == "" {
		return nil, errors.New("emqx: нужны адрес API и ключ API")
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	return &Client{
		base:   strings.TrimSuffix(cfg.URL, "/") + "/api/v5",
		key:    cfg.Key,
		secret: cfg.Secret,
		http:   &http.Client{Timeout: timeout},
	}, nil
}

// Ban запрещает подключение клиента clientID до until (POST /banned,
// as = clientid). Идентификатор клиента на слушателе устройств — CN
// сертификата (mqtt.peer_cert_as_clientid = cn), то есть device_id:
// запрет действует на любой сертификат устройства, в том числе ещё не
// попавший в список отзыва. Запрет с тем же идентификатором уже есть
// (повтор отзыва, ALREADY_EXISTS) — он заменяется новым: прежний мог
// истекать раньше.
func (c *Client) Ban(ctx context.Context, clientID string, until time.Time, reason string) error {
	body := map[string]string{
		"as":     "clientid",
		"who":    clientID,
		"until":  until.UTC().Format(time.RFC3339),
		"reason": reason,
	}
	status, raw, err := c.do(ctx, http.MethodPost, "/banned", body)
	if err != nil {
		return err
	}
	if status == http.StatusBadRequest && apiCode(raw) == "ALREADY_EXISTS" {
		if err := c.unban(ctx, clientID); err != nil {
			return err
		}
		if status, raw, err = c.do(ctx, http.MethodPost, "/banned", body); err != nil {
			return err
		}
	}
	if status != http.StatusOK {
		return fmt.Errorf("emqx: запрет клиента %s: %d %s", clientID, status, raw)
	}
	return nil
}

func (c *Client) unban(ctx context.Context, clientID string) error {
	status, raw, err := c.do(ctx, http.MethodDelete, "/banned/clientid/"+url.PathEscape(clientID), nil)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent && status != http.StatusNotFound {
		return fmt.Errorf("emqx: снятие запрета клиента %s: %d %s", clientID, status, raw)
	}
	return nil
}

// Online — у клиента clientID есть активная сессия (GET
// /clients/{clientid}: 200 — есть, 404 — нет).
func (c *Client) Online(ctx context.Context, clientID string) (bool, error) {
	status, raw, err := c.do(ctx, http.MethodGet, "/clients/"+url.PathEscape(clientID), nil)
	if err != nil {
		return false, err
	}
	switch status {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, fmt.Errorf("emqx: сессия %s: %d %s", clientID, status, raw)
	}
}

// Kick разрывает активную сессию клиента clientID (DELETE
// /clients/{clientid}). false — сессии не было (404 CLIENTID_NOT_FOUND):
// не ошибка (10f/04, BrokerControl.Terminate). EMQX 5.8.9 разрывает сессию
// уже при создании запрета (Ban), поэтому после запрета Kick обычно
// отвечает false; он остаётся шагом 4 последовательности на случай, когда
// запрет сессию не закрыл (другая версия брокера, гонка с
// переподключением).
func (c *Client) Kick(ctx context.Context, clientID string) (bool, error) {
	status, raw, err := c.do(ctx, http.MethodDelete, "/clients/"+url.PathEscape(clientID), nil)
	if err != nil {
		return false, err
	}
	switch status {
	case http.StatusNoContent:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, fmt.Errorf("emqx: разрыв сессии %s: %d %s", clientID, status, raw)
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if err != nil {
		return 0, nil, err
	}
	req.SetBasicAuth(c.key, c.secret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("emqx: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // тело прочитано
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return 0, nil, fmt.Errorf("emqx: %s %s: %w", method, path, err)
	}
	return resp.StatusCode, raw, nil
}

// apiCode — поле code ответа об ошибке API EMQX.
func apiCode(raw []byte) string {
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &e) //nolint:errcheck // нет кода — пустая строка
	return e.Code
}
