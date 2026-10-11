// Package broker — публикация команд устройству через HTTP API брокера
// EMQX (C4 L4 10h/08, BrokerPublisher; R1.2.3): POST /api/v5/publish. Не
// клиент MQTT: прикладные сервисы MQTT для отправки не используют
// (13a-technology-stack.md, раздел 4.3) — своя сессия с брокером в
// каждом поде ради редких команд была бы лишней.
package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"alveola/internal/device/runtime/app/commands"
)

// Config — HTTP API брокера: адрес панели (provisioning.broker_api_url) и
// ключ API (provisioning.broker_api_key, broker_api_secret) — тот же
// ключ, что у отзыва сертификатов (R1.1.5).
type Config struct {
	URL    string
	Key    string
	Secret string
	// Timeout — предел запроса; 0 — 5 с.
	Timeout time.Duration
}

// Publisher — commands.Broker.
type Publisher struct {
	url    string
	key    string
	secret string
	client *http.Client
}

var _ commands.Broker = (*Publisher)(nil)

// New возвращает публикатор.
func New(cfg Config) (*Publisher, error) {
	if cfg.URL == "" || cfg.Key == "" || cfg.Secret == "" {
		return nil, errors.New("broker: нужны адрес и ключ HTTP API брокера")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 5 * time.Second
	}
	return &Publisher{url: strings.TrimRight(cfg.URL, "/"), key: cfg.Key, secret: cfg.Secret,
		client: &http.Client{Timeout: cfg.Timeout}}, nil
}

// noSubscribers — код причины ответа 202 EMQX: у топика нет подписчиков.
const noSubscribers = 16

// Publish — commands.Broker: QoS 1, без retain (удержанная команда
// досталась бы устройству при каждой подписке, в том числе после
// истечения). 200 — передано подписчику; 202 с кодом 16 — подписчика нет.
func (p *Publisher) Publish(ctx context.Context, topic string, payload []byte) (bool, error) {
	body, err := json.Marshal(map[string]any{
		"topic": topic, "payload": string(payload), "payload_encoding": "plain", "qos": 1, "retain": false,
	})
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url+"/api/v5/publish", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.SetBasicAuth(p.key, p.secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return false, fmt.Errorf("broker: публикация: %w", err)
	}
	defer resp.Body.Close()                               //nolint:errcheck // тело прочитано
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096)) //nolint:errcheck // тело — только для разбора причины
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusAccepted:
		var r struct {
			ReasonCode int `json:"reason_code"`
		}
		if json.Unmarshal(raw, &r) == nil && r.ReasonCode == noSubscribers {
			return false, nil
		}
		return false, fmt.Errorf("broker: публикация принята с кодом %s", raw)
	default:
		return false, fmt.Errorf("broker: публикация: %d %s", resp.StatusCode, raw)
	}
}
