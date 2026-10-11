// Package oidcclient — обмен с Keycloak внутри периметра для BFF (C4 L4
// 10a/03-bff-session-manager.puml, KeycloakExchanger): адрес запроса
// авторизации, обмен кода с PKCE, обновление токенов, выход.
package oidcclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"alveola/internal/gateway/app/session"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/config"
)

// Client — session.OIDC для конфиденциального клиента области клиентов
// (oidc.client_id, oidc.client_secret, oidc.redirect_url).
//
// Документ обнаружения запрашивается при первом обращении, а не при
// создании: недоступный Keycloak не мешает процессу подняться (как у
// authn.Authenticator), а вход в это время отвечает 503. Повтор
// обнаружения после отказа — не чаще retryAfter.
type Client struct {
	issuer   string
	clientID string
	secret   config.Secret
	redirect string
	http     *http.Client
	// authParams — дополнительные параметры запроса авторизации: у входа
	// в консоль поддержки — свежий вход и уровень второго фактора
	// (NewConsole).
	authParams url.Values

	mu          sync.Mutex
	provider    *oidc.Provider
	endSession  string
	lastAttempt time.Time
	retryAfter  time.Duration
}

var _ session.OIDC = (*Client)(nil)

// New возвращает клиента. Без адреса возврата или секрета вход через BFF
// невозможен — ошибка.
func New(cfg config.OIDC, httpClient *http.Client) (*Client, error) {
	if cfg.IssuerURL == "" || cfg.ClientID == "" || cfg.RedirectURL == "" || cfg.ClientSecret.Reveal() == "" {
		return nil, errors.New("oidcclient: для входа через BFF нужны oidc.issuer_url, client_id, client_secret и redirect_url")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{
		issuer: strings.TrimSuffix(cfg.IssuerURL, "/"), clientID: cfg.ClientID,
		secret: cfg.ClientSecret, redirect: cfg.RedirectURL, http: httpClient,
		retryAfter: 10 * time.Second,
	}, nil
}

// NewConsole возвращает клиента входа в консоль поддержки (R1.4.1):
// конфиденциальный клиент области сотрудников (oidc.platform_issuer_url,
// platform_client_id, platform_client_secret, platform_redirect_url).
//
// Каждый запрос авторизации требует свежего входа с вторым фактором:
// prompt=login (Keycloak спрашивает пароль и код, даже если сессия
// области жива) и acr_values=mfa. Подтверждение второго фактора у
// сотрудника действует 15 минут (authn.StaffPolicy): вход, переиспользующий
// сессию Keycloak, выдал бы токен с давним auth_time, и консоль сразу
// потребовала бы повторного подтверждения. Свежий вход даёт полные
// 15 минут; по их истечении страница консоли снова ведёт на вход.
func NewConsole(cfg config.OIDC, httpClient *http.Client) (*Client, error) {
	if cfg.PlatformIssuerURL == "" || cfg.PlatformClientID == "" || cfg.PlatformRedirectURL == "" ||
		cfg.PlatformClientSecret.Reveal() == "" {
		return nil, errors.New("oidcclient: для входа в консоль нужны oidc.platform_issuer_url, platform_client_id, " +
			"platform_client_secret и platform_redirect_url")
	}
	c, err := New(config.OIDC{
		IssuerURL: cfg.PlatformIssuerURL, ClientID: cfg.PlatformClientID,
		ClientSecret: cfg.PlatformClientSecret, RedirectURL: cfg.PlatformRedirectURL,
	}, httpClient)
	if err != nil {
		return nil, err
	}
	c.authParams = url.Values{"prompt": {"login"}, "acr_values": {authn.ACRMFA}}
	return c, nil
}

// config возвращает параметры OAuth 2.0, выполняя обнаружение при первом
// обращении.
func (c *Client) config(ctx context.Context) (*oidc.Provider, oauth2.Config, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.provider == nil {
		if !c.lastAttempt.IsZero() && time.Since(c.lastAttempt) < c.retryAfter {
			return nil, oauth2.Config{}, errors.New("oidcclient: обнаружение отложено после отказа")
		}
		c.lastAttempt = time.Now()
		p, err := oidc.NewProvider(oidc.ClientContext(ctx, c.http), c.issuer)
		if err != nil {
			return nil, oauth2.Config{}, fmt.Errorf("oidcclient: обнаружение %s: %w", c.issuer, err)
		}
		var meta struct {
			EndSession string `json:"end_session_endpoint"`
		}
		if err := p.Claims(&meta); err != nil {
			return nil, oauth2.Config{}, fmt.Errorf("oidcclient: документ обнаружения: %w", err)
		}
		c.provider, c.endSession = p, meta.EndSession
	}
	return c.provider, oauth2.Config{
		ClientID:     c.clientID,
		ClientSecret: c.secret.Reveal(),
		RedirectURL:  c.redirect,
		Endpoint:     oauth2.Endpoint{AuthURL: c.provider.Endpoint().AuthURL, TokenURL: c.provider.Endpoint().TokenURL, AuthStyle: oauth2.AuthStyleInParams},
		// openid — токен идентификации (nonce, выход); email и profile —
		// адрес, его подтверждение и имя в токене доступа (GET /me).
		Scopes: []string{oidc.ScopeOpenID, "email", "profile"},
	}, nil
}

// AuthCodeURL — session.OIDC. kc_idp_hint — параметр Keycloak: сразу
// перенаправить к корпоративному IdP организации, минуя форму входа.
func (c *Client) AuthCodeURL(ctx context.Context, state, nonce, challenge, idpHint string) (string, error) {
	_, cfg, err := c.config(ctx)
	if err != nil {
		return "", err
	}
	opts := []oauth2.AuthCodeOption{
		oidc.Nonce(nonce),
		oauth2.SetAuthURLParam("code_challenge", challenge),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	}
	if idpHint != "" {
		opts = append(opts, oauth2.SetAuthURLParam("kc_idp_hint", idpHint))
	}
	for k, vs := range c.authParams {
		for _, v := range vs {
			opts = append(opts, oauth2.SetAuthURLParam(k, v))
		}
	}
	return cfg.AuthCodeURL(state, opts...), nil
}

// Exchange — session.OIDC.
func (c *Client) Exchange(ctx context.Context, code string, verifier config.Secret, nonce string) (session.Tokens, error) {
	p, cfg, err := c.config(ctx)
	if err != nil {
		return session.Tokens{}, err
	}
	tok, err := cfg.Exchange(oidc.ClientContext(ctx, c.http), code, oauth2.VerifierOption(verifier.Reveal()))
	if err != nil {
		return session.Tokens{}, grantError(err)
	}
	rawID, _ := tok.Extra("id_token").(string) //nolint:errcheck // отсутствие проверяется ниже
	if rawID == "" {
		return session.Tokens{}, errors.New("oidcclient: в ответе нет id_token")
	}
	idt, err := p.VerifierContext(oidc.ClientContext(ctx, c.http), &oidc.Config{ClientID: c.clientID}).Verify(ctx, rawID)
	if err != nil {
		return session.Tokens{}, fmt.Errorf("%w: id_token: %w", session.ErrInvalidGrant, err)
	}
	if idt.Nonce != nonce {
		return session.Tokens{}, fmt.Errorf("%w: nonce id_token не совпадает с запросом", session.ErrInvalidGrant)
	}
	return session.Tokens{
		Access:  config.Secret(tok.AccessToken),
		Refresh: config.Secret(tok.RefreshToken),
		ID:      config.Secret(rawID),
		Expiry:  tok.Expiry.UTC(),
	}, nil
}

// Refresh — session.OIDC.
func (c *Client) Refresh(ctx context.Context, refresh config.Secret) (session.Tokens, error) {
	_, cfg, err := c.config(ctx)
	if err != nil {
		return session.Tokens{}, err
	}
	// Истёкший токен доступа заставляет источник обратиться за новым.
	src := cfg.TokenSource(oidc.ClientContext(ctx, c.http), &oauth2.Token{
		RefreshToken: refresh.Reveal(), Expiry: time.Unix(1, 0),
	})
	tok, err := src.Token()
	if err != nil {
		return session.Tokens{}, grantError(err)
	}
	rawID, _ := tok.Extra("id_token").(string) //nolint:errcheck // пустой — сохраняется прежний
	return session.Tokens{
		Access:  config.Secret(tok.AccessToken),
		Refresh: config.Secret(tok.RefreshToken),
		ID:      config.Secret(rawID),
		Expiry:  tok.Expiry.UTC(),
	}, nil
}

// Logout — session.OIDC: выход по токену обновления на конечной точке
// завершения сессии (end_session_endpoint) с аутентификацией клиента —
// без перенаправления браузера (ответ POST /auth/logout — 204).
func (c *Client) Logout(ctx context.Context, refresh config.Secret) error {
	if _, _, err := c.config(ctx); err != nil {
		return err
	}
	if c.endSession == "" {
		return errors.New("oidcclient: в документе обнаружения нет end_session_endpoint")
	}
	form := url.Values{
		"client_id": {c.clientID}, "client_secret": {c.secret.Reveal()}, "refresh_token": {refresh.Reveal()},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endSession, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("oidcclient: выход: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // ошибка закрытия тела ответа значения не имеет

	// Тело — только для сообщения об ошибке.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024)) //nolint:errcheck // см. выше
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oidcclient: выход: HTTP %d: %s", resp.StatusCode, body)
	}
	return nil
}

// grantError — отказ поставщика в коде или токене обновления
// (invalid_grant, RFC 6749, раздел 5.2) — session.ErrInvalidGrant; прочее
// — как есть (недоступность).
func grantError(err error) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && (re.ErrorCode == "invalid_grant" || re.Response != nil && re.Response.StatusCode == http.StatusBadRequest) {
		return fmt.Errorf("%w: %s", session.ErrInvalidGrant, re.ErrorCode)
	}
	return fmt.Errorf("oidcclient: %w", err)
}
