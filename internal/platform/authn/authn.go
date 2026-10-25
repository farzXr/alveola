package authn

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
)

// Authenticator проверяет токены OIDC обеих областей Keycloak
// (C4 L4 10a/04-authn-middleware.puml): подпись ключом поставщика
// (JWKS, алгоритмы перечнем), издателя, адресата (aud — строка либо
// массив), срок, и разбирает утверждения в Principal.
//
// Обращений к сети при создании нет: документ обнаружения
// (/.well-known/openid-configuration) запрашивается при первой проверке
// токена области и кэшируется. Поэтому недоступный Keycloak не мешает
// процессу подняться, а проверка токена в это время отвечает 503.
type Authenticator struct {
	realms []*realm
	clock  clock.Clock
	skew   time.Duration
	client *http.Client
	minRef time.Duration
}

// realm — проверяющий одной области.
type realm struct {
	kind     Realm
	issuer   string
	clientID string

	mu          sync.Mutex
	verifier    *oidc.IDTokenVerifier
	lastAttempt time.Time
}

// Option — параметр Authenticator.
type Option func(*Authenticator)

// WithClock — источник времени для проверки срока токена (тесты).
func WithClock(c clock.Clock) Option { return func(a *Authenticator) { a.clock = c } }

// WithHTTPClient — клиент HTTP для обнаружения и JWKS.
func WithHTTPClient(c *http.Client) Option { return func(a *Authenticator) { a.client = c } }

// WithJWKSRefreshInterval — минимальный интервал перезапроса набора
// ключей и повторного обнаружения после отказа (5 мин).
func WithJWKSRefreshInterval(d time.Duration) Option {
	return func(a *Authenticator) { a.minRef = d }
}

// clockSkew — допуск расхождения часов с поставщиком при проверке срока.
const clockSkew = 30 * time.Second

// New возвращает проверяющий для областей из конфигурации oidc. Область
// без issuer_url не принимается: токены её издателя отвергаются. Хотя бы
// одна область обязательна.
func New(cfg config.OIDC, opts ...Option) (*Authenticator, error) {
	a := &Authenticator{
		clock:  clock.System{},
		skew:   clockSkew,
		client: &http.Client{Timeout: 10 * time.Second},
		minRef: 5 * time.Minute,
	}
	for _, o := range opts {
		o(a)
	}
	add := func(kind Realm, issuer, clientID string) error {
		if issuer == "" {
			return nil
		}
		if clientID == "" {
			return fmt.Errorf("authn: у области %s не задан client_id", kind)
		}
		a.realms = append(a.realms, &realm{kind: kind, issuer: strings.TrimSuffix(issuer, "/"), clientID: clientID})
		return nil
	}
	if err := add(RealmClient, cfg.IssuerURL, cfg.ClientID); err != nil {
		return nil, err
	}
	if err := add(RealmPlatform, cfg.PlatformIssuerURL, cfg.PlatformClientID); err != nil {
		return nil, err
	}
	if len(a.realms) == 0 {
		return nil, errors.New("authn: не задана ни одна область (oidc.issuer_url, oidc.platform_issuer_url)")
	}
	return a, nil
}

// Ошибки проверки. Наружу уходит только вид (401 без детализации:
// «подпись неверна» и «срок истёк» — разные сведения для атакующего,
// 10a/04, ErrUnauthenticated); подробности — в журнал.
var (
	errMalformed     = errors.New("authn: токен не разбирается")
	errUnknownIssuer = errors.New("authn: издатель токена не из числа областей платформы")
)

// Verify проверяет токен raw и возвращает субъекта. Ошибки:
// apperr.Unauthenticated — токен невалиден (подпись, издатель, адресат,
// срок, утверждения); apperr.Unavailable — поставщик идентичности
// недоступен и ключей для проверки нет.
func (a *Authenticator) Verify(ctx context.Context, raw string) (Principal, error) {
	iss, err := unverifiedIssuer(raw)
	if err != nil {
		return Principal{}, apperr.Wrap(apperr.Unauthenticated, err)
	}
	var r *realm
	for _, candidate := range a.realms {
		if candidate.issuer == iss {
			r = candidate
		}
	}
	if r == nil {
		return Principal{}, apperr.Wrap(apperr.Unauthenticated, fmt.Errorf("%w: %q", errUnknownIssuer, iss))
	}

	verifier, err := a.verifier(ctx, r)
	if err != nil {
		return Principal{}, apperr.Wrap(apperr.Unavailable, err)
	}
	failure := &fetchFailure{}
	token, err := verifier.Verify(context.WithValue(ctx, fetchFailureKey{}, failure), raw)
	if err != nil {
		if failure.err != nil {
			return Principal{}, apperr.Wrap(apperr.Unavailable, failure.err)
		}
		return Principal{}, apperr.Wrap(apperr.Unauthenticated, fmt.Errorf("authn: %w", err))
	}
	p, err := principalOf(r.kind, token)
	if err != nil {
		return Principal{}, apperr.Wrap(apperr.Unauthenticated, err)
	}
	return p, nil
}

// verifier возвращает проверяющий области, выполняя обнаружение при
// первом обращении. После отказа повтор — не раньше minRef: поток
// запросов при недоступном Keycloak не превращается в поток обнаружений.
func (a *Authenticator) verifier(ctx context.Context, r *realm) (*oidc.IDTokenVerifier, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.verifier != nil {
		return r.verifier, nil
	}
	now := a.clock.Now()
	if !r.lastAttempt.IsZero() && now.Sub(r.lastAttempt) < a.minRef {
		return nil, fmt.Errorf("authn: обнаружение области %s отложено после отказа", r.kind)
	}
	r.lastAttempt = now

	// Обнаружение проверяет, что issuer документа совпадает с
	// настроенным: подмена документа другим издателем отвергается.
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, a.client), r.issuer)
	if err != nil {
		return nil, fmt.Errorf("authn: обнаружение области %s: %w", r.kind, err)
	}
	var meta struct {
		JWKSURL string `json:"jwks_uri"`
	}
	if err := provider.Claims(&meta); err != nil || meta.JWKSURL == "" {
		return nil, fmt.Errorf("authn: в документе обнаружения области %s нет jwks_uri", r.kind)
	}
	keys := &keySet{jwksURL: meta.JWKSURL, client: a.client, minRefresh: a.minRef, now: a.clock.Now}
	algs := make([]string, len(allowedAlgs))
	for i, alg := range allowedAlgs {
		algs[i] = string(alg)
	}
	r.verifier = oidc.NewVerifier(r.issuer, keys, &oidc.Config{
		ClientID:             r.clientID,
		SupportedSigningAlgs: algs,
		// Допуск расхождения часов: токен считается истёкшим через skew
		// после exp.
		Now: func() time.Time { return a.clock.Now().Add(-a.skew) },
	})
	return r.verifier, nil
}

// unverifiedIssuer читает iss из тела токена БЕЗ проверки подписи —
// только чтобы выбрать область; подпись и издателя затем проверяет
// проверяющий этой области.
func unverifiedIssuer(raw string) (string, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", errMalformed
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", errMalformed
	}
	var c struct {
		Issuer string `json:"iss"`
	}
	if err := json.Unmarshal(body, &c); err != nil {
		return "", errMalformed
	}
	return strings.TrimSuffix(c.Issuer, "/"), nil
}

// claims — утверждения токена Keycloak, которые читает платформа
// (05-api-contracts-overview.md, раздел 2.5).
type claims struct {
	Subject string `json:"sub"`
	// Email, EmailVerified, Name — утверждения областей email и profile:
	// кто это (R0.4.2: GET /me, подтверждение адреса владельца, FR-5).
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
	TenantID      string `json:"tenant_id"`
	// IdentityProvider — псевдоним провайдера федерированного входа
	// (R1.8.3).
	IdentityProvider string   `json:"identity_provider"`
	ACR              string   `json:"acr"`
	AMR              []string `json:"amr"`
	AuthTime         int64    `json:"auth_time"`
	RealmAccess      struct {
		Roles []string `json:"roles"`
	} `json:"realm_access"`
}

func principalOf(kind Realm, token *oidc.IDToken) (Principal, error) {
	var c claims
	if err := token.Claims(&c); err != nil {
		return Principal{}, fmt.Errorf("authn: утверждения: %w", err)
	}
	userID, err := uuid.Parse(c.Subject)
	if err != nil {
		return Principal{}, errors.New("authn: sub — не UUID учётной записи Keycloak")
	}
	p := Principal{
		Realm:         kind,
		Subject:       c.Subject,
		UserID:        userID,
		Email:         c.Email,
		EmailVerified: c.EmailVerified,
		Name:          c.Name,
		ACR:           c.ACR,
		AMR:           c.AMR,
		ExpiresAt:     token.Expiry,
	}
	if c.AuthTime > 0 {
		p.AuthTime = time.Unix(c.AuthTime, 0).UTC()
	}
	switch kind {
	case RealmClient:
		// tenant_id выставляет hardcoded-mapper по alias IdP (13a,
		// раздел 6.1); его отсутствие — пользователь ещё без организации.
		if c.TenantID != "" {
			tenantID, err := uuid.Parse(c.TenantID)
			if err != nil {
				return Principal{}, errors.New("authn: tenant_id — не UUID")
			}
			p.TenantID = tenantID
		}
		p.IdpAlias = c.IdentityProvider
		// Роли организации в токене нет и из него не читается
		// (authorization-model.md, раздел 3): решения — по источнику
		// истины, отображение — orgRole ответа GET /me (R1.3.3, сверка
		// R0.10.6, G1-74). Роль сотрудника платформы из области клиентов
		// не принимается.
	case RealmPlatform:
		// Сотрудник платформы организации не принадлежит: tenant_id из
		// его токена не читается.
		if slices.Contains(c.RealmAccess.Roles, PlatformSupport) {
			p.PlatformRole = PlatformSupport
		}
	}
	return p, nil
}
