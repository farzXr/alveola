package session

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
)

// authRequestTTL — срок жизни запроса авторизации (10a/03, AuthRequest:
// 10 минут): дольше пользователь на странице входа не задерживается, а
// неиспользованные записи не копятся.
const authRequestTTL = 10 * time.Minute

// refreshBefore — за сколько до истечения токена доступа он обновляется:
// токен, истекающий во время обработки запроса, отверг бы проверку.
const refreshBefore = 30 * time.Second

// Manager — вход, разрешение и завершение сессий.
type Manager struct {
	store    Store
	oidc     OIDC
	verifier Verifier
	clock    clock.Clock
	ttl      time.Duration
	logger   *slog.Logger
	hook     PrincipalHook
	// realm — область, токены которой принимает менеджер: клиентов у BFF
	// клиентского API, сотрудников у входа в консоль поддержки (R1.4.1).
	realm authn.Realm
	// federation — допуск входа через корпоративного провайдера (R1.8.3);
	// nil — федерированный вход не допускается.
	federation Federation
}

// Federation — допуск входа через корпоративного провайдера
// идентификации организации (FR-3; R1.8.3): признак corporate-sso
// организации, тариф, настройки провайдера, домен адреса и организация
// учётной записи (порт Identity & Access, CheckFederatedLogin). Отказ —
// apperr.Forbidden, отказ проверяющих служб — apperr.Unavailable.
type Federation interface {
	// Admit — вход через провайдера alias допустим. p == nil — проверка
	// до перенаправления к провайдеру; иначе — субъект проверенного токена
	// после возврата либо после обновления токенов.
	Admit(ctx context.Context, alias string, p *authn.Principal) error
}

// WithFederation — допуск федерированного входа. Без него вход с idpAlias
// и сессия с токеном федерированного входа отвергаются: процесс, которому
// федерацию не подключили, её не допускает.
func WithFederation(f Federation) Option { return func(m *Manager) { m.federation = f } }

var errNoFederation = errors.New("session: федерированный вход не подключён")

// admit — допуск федерированного входа; вход через управляемую область
// (alias пуст) проверки не требует.
func (m *Manager) admit(ctx context.Context, alias string, p *authn.Principal) error {
	if alias == "" {
		return nil
	}
	if m.federation == nil {
		return apperr.Wrap(apperr.Forbidden, errNoFederation)
	}
	return m.federation.Admit(ctx, alias, p)
}

// PrincipalHook вызывается после входа и после обновления токенов, если
// изменились организация или подтверждение адреса субъекта: сверка
// профиля пользователя (just-in-time, R0.4.3). Ошибки хук обрабатывает
// сам — вход от него не зависит.
type PrincipalHook func(ctx context.Context, p authn.Principal)

// Option — параметр Manager.
type Option func(*Manager)

// WithPrincipalHook — хук входа и смены утверждений.
func WithPrincipalHook(h PrincipalHook) Option { return func(m *Manager) { m.hook = h } }

// WithRealm — область токенов сессий менеджера; по умолчанию —
// authn.RealmClient. Консоль поддержки (R1.4.1) — authn.RealmPlatform:
// сессия консоли с токеном области клиентов, как и сессия веб-клиента с
// токеном сотрудника, отвергается при входе и при каждом разрешении.
func WithRealm(r authn.Realm) Option { return func(m *Manager) { m.realm = r } }

// NewManager возвращает менеджер сессий со сроком сессии ttl
// (session.ttl).
func NewManager(store Store, oidc OIDC, verifier Verifier, clk clock.Clock, ttl time.Duration, logger *slog.Logger, opts ...Option) *Manager {
	m := &Manager{store: store, oidc: oidc, verifier: verifier, clock: clk, ttl: ttl, logger: logger, realm: authn.RealmClient}
	for _, o := range opts {
		o(m)
	}
	return m
}

// returnToPattern — относительный путь (контракт: '^/[^/].*$'). Путь
// вида «//host» браузер понял бы как адрес другого сайта — открытое
// перенаправление после входа; обратная косая черта — то же в части
// браузеров.
var returnToPattern = regexp.MustCompile(`^/([^/\\][^\\]*)?$`)

var (
	errBadReturnTo  = errors.New("session: returnTo — не относительный путь")
	errUnknownState = errors.New("session: неизвестный, истёкший или уже использованный state")
	errWrongRealm   = errors.New("session: токен не той области Keycloak")
)

// BeginLogin сохраняет параметры запроса авторизации и возвращает адрес
// страницы входа поставщика. returnTo — путь возврата после входа
// (пусто — «/»); абсолютный адрес — apperr.BadRequest.
func (m *Manager) BeginLogin(ctx context.Context, returnTo, idpHint string) (string, error) {
	if returnTo == "" {
		returnTo = "/"
	}
	if !returnToPattern.MatchString(returnTo) {
		return "", apperr.Wrap(apperr.BadRequest, errBadReturnTo)
	}
	// Вход через корпоративного провайдера проверяется до перенаправления
	// (R1.8.3): иначе пользователь выключенной организации прошёл бы вход у
	// своего провайдера и получил отказ только после возврата.
	if err := m.admit(ctx, idpHint, nil); err != nil {
		return "", err
	}
	state, err := randomToken()
	if err != nil {
		return "", err
	}
	nonce, err := randomToken()
	if err != nil {
		return "", err
	}
	verifier, err := randomToken()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	req := AuthRequest{
		State: state, Nonce: nonce, Verifier: config.Secret(verifier),
		ReturnTo: returnTo, CreatedAt: m.clock.Now(),
	}
	if err := m.store.SaveAuthRequest(ctx, req, authRequestTTL); err != nil {
		return "", apperr.Wrap(apperr.Unavailable, fmt.Errorf("session: запрос авторизации: %w", err))
	}
	u, err := m.oidc.AuthCodeURL(ctx, state, nonce, challenge, idpHint)
	if err != nil {
		return "", apperr.Wrap(apperr.Unavailable, fmt.Errorf("session: адрес входа: %w", err))
	}
	return u, nil
}

// CompleteLogin завершает вход по коду авторизации: проверяет state
// (одноразовый), обменивает код с проверочным кодом PKCE, проверяет nonce
// и токен доступа и создаёт НОВУЮ сессию — идентификатор после
// аутентификации всегда новый (защита от фиксации сессии, 05, раздел 2.4).
// Возвращает сессию, субъекта и путь возврата.
func (m *Manager) CompleteLogin(ctx context.Context, code, state string) (Session, authn.Principal, string, error) {
	req, err := m.store.TakeAuthRequest(ctx, state)
	if errors.Is(err, ErrNotFound) {
		return Session{}, authn.Principal{}, "", apperr.Wrap(apperr.BadRequest, errUnknownState)
	}
	if err != nil {
		return Session{}, authn.Principal{}, "", apperr.Wrap(apperr.Unavailable, fmt.Errorf("session: запрос авторизации: %w", err))
	}
	tokens, err := m.oidc.Exchange(ctx, code, req.Verifier, req.Nonce)
	if err != nil {
		return Session{}, authn.Principal{}, "", grantError(err)
	}
	p, err := m.principal(ctx, tokens)
	if err != nil {
		return Session{}, authn.Principal{}, "", err
	}
	// Федерированный вход допускается по утверждениям токена, а не по
	// параметру запроса: провайдера мог выбрать и сам пользователь на
	// странице Keycloak. Отказ завершает сессию в Keycloak — иначе
	// следующий вход прошёл бы без провайдера по его сессии.
	if err := m.admit(ctx, p.IdpAlias, &p); err != nil {
		if lerr := m.oidc.Logout(ctx, tokens.Refresh); lerr != nil {
			m.logger.WarnContext(ctx, "выход в Keycloak после отказа во входе не выполнен", "err", lerr)
		}
		return Session{}, authn.Principal{}, "", err
	}
	id, err := randomToken()
	if err != nil {
		return Session{}, authn.Principal{}, "", err
	}
	csrf, err := randomToken()
	if err != nil {
		return Session{}, authn.Principal{}, "", err
	}
	s := Session{
		ID: id, UserID: p.UserID, TenantID: p.TenantID, EmailVerified: p.EmailVerified,
		Tokens: tokens, CSRFToken: csrf, CreatedAt: m.clock.Now(),
	}
	if err := m.store.Save(ctx, s, m.ttl); err != nil {
		return Session{}, authn.Principal{}, "", apperr.Wrap(apperr.Unavailable, fmt.Errorf("session: сохранение: %w", err))
	}
	if m.hook != nil {
		m.hook(ctx, p)
	}
	return s, p, req.ReturnTo, nil
}

var errNoSession = errors.New("session: сессии нет или она истекла")

// Resolve возвращает сессию id и субъекта запроса. Токен доступа,
// истекающий в ближайшие 30 секунд, обновляется. Сессии нет либо
// поставщик отверг обновление — apperr.Unauthenticated (сессия при этом
// удаляется); хранилище или поставщик недоступны — apperr.Unavailable.
func (m *Manager) Resolve(ctx context.Context, id string) (Session, authn.Principal, error) {
	s, err := m.store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return Session{}, authn.Principal{}, apperr.Wrap(apperr.Unauthenticated, errNoSession)
	}
	if err != nil {
		return Session{}, authn.Principal{}, apperr.Wrap(apperr.Unavailable, fmt.Errorf("session: чтение: %w", err))
	}
	if m.clock.Now().Add(refreshBefore).Before(s.Tokens.Expiry) {
		p, err := m.principal(ctx, s.Tokens)
		if err == nil || !apperr.Is(err, apperr.Unauthenticated) {
			return s, p, err
		}
		// Токен не прошёл проверку раньше срока (смена ключей поставщика):
		// обновление выдаст токен с новым ключом.
	}
	return m.Refresh(ctx, s)
}

// Refresh обновляет токены сессии немедленно. Кроме истечения токена
// доступа нужен, когда изменились утверждения учётной записи: после
// регистрации организации (tenant_id, R0.4.3) новый токен несёт её сразу,
// не дожидаясь истечения прежнего.
func (m *Manager) Refresh(ctx context.Context, s Session) (Session, authn.Principal, error) {
	tokens, err := m.oidc.Refresh(ctx, s.Tokens.Refresh)
	if errors.Is(err, ErrInvalidGrant) {
		if derr := m.store.Delete(ctx, s.ID); derr != nil {
			m.logger.WarnContext(ctx, "сессия не удалена после отказа в обновлении", "err", derr)
		}
		return Session{}, authn.Principal{}, apperr.Wrap(apperr.Unauthenticated, err)
	}
	if err != nil {
		return Session{}, authn.Principal{}, apperr.Wrap(apperr.Unavailable, fmt.Errorf("session: обновление токенов: %w", err))
	}
	if tokens.ID.Reveal() == "" {
		// Keycloak при обновлении может не вернуть токен идентификации —
		// для выхода нужен прежний.
		tokens.ID = s.Tokens.ID
	}
	p, err := m.principal(ctx, tokens)
	if err != nil {
		return Session{}, authn.Principal{}, err
	}
	if p.UserID != s.UserID {
		return Session{}, authn.Principal{}, apperr.Wrap(apperr.Unauthenticated, errors.New("session: обновлённый токен другого пользователя"))
	}
	// Федерированная сессия перепроверяется при каждом обновлении токенов
	// (R1.8.3): выключенный признак организации, выключенный провайдер или
	// смена тарифа завершают её в пределах срока токена доступа, а не
	// через срок сессии.
	if err := m.admit(ctx, p.IdpAlias, &p); err != nil {
		if !apperr.Is(err, apperr.Forbidden) {
			return Session{}, authn.Principal{}, err
		}
		if derr := m.store.Delete(ctx, s.ID); derr != nil {
			m.logger.WarnContext(ctx, "сессия не удалена после отказа во входе через провайдера", "err", derr)
		}
		if lerr := m.oidc.Logout(ctx, tokens.Refresh); lerr != nil {
			m.logger.WarnContext(ctx, "выход в Keycloak после отказа во входе не выполнен", "err", lerr)
		}
		return Session{}, authn.Principal{}, apperr.Wrap(apperr.Unauthenticated, err)
	}
	changed := s.TenantID != p.TenantID || s.EmailVerified != p.EmailVerified
	s.Tokens = tokens
	s.TenantID, s.EmailVerified = p.TenantID, p.EmailVerified
	if err := m.store.Update(ctx, s); errors.Is(err, ErrNotFound) {
		// Сессию удалили, пока шло обновление (выход в другой вкладке).
		return Session{}, authn.Principal{}, apperr.Wrap(apperr.Unauthenticated, errNoSession)
	} else if err != nil {
		return Session{}, authn.Principal{}, apperr.Wrap(apperr.Unavailable, fmt.Errorf("session: сохранение: %w", err))
	}
	if changed && m.hook != nil {
		m.hook(ctx, p)
	}
	return s, p, nil
}

// End завершает сессию: удаляет её из хранилища и завершает сессию
// пользователя в Keycloak (выход, US-103). Отказ Keycloak выход не
// отменяет — серверной сессии уже нет, а сессия Keycloak истечёт сама;
// он пишется в журнал.
func (m *Manager) End(ctx context.Context, s Session) error {
	if err := m.store.Delete(ctx, s.ID); err != nil {
		return apperr.Wrap(apperr.Unavailable, fmt.Errorf("session: удаление: %w", err))
	}
	if err := m.oidc.Logout(ctx, s.Tokens.Refresh); err != nil {
		m.logger.WarnContext(ctx, "выход в Keycloak не выполнен", "err", err)
	}
	return nil
}

// Discard удаляет серверную сессию id без выхода в Keycloak: прежняя
// сессия браузера, замещённая новым входом. Отказ хранилища — в журнал:
// новый вход от него не зависит, а старая запись истечёт сама.
func (m *Manager) Discard(ctx context.Context, id string) {
	if err := m.store.Delete(ctx, id); err != nil {
		m.logger.WarnContext(ctx, "прежняя сессия не удалена", "err", err)
	}
}

// EndUser удаляет все сессии пользователя: смена роли и исключение
// участника (10a/03, invalidationRule; R0.4.8). Сессии Keycloak не
// завершаются — их отключает отключение учётной записи.
func (m *Manager) EndUser(ctx context.Context, userID uuid.UUID) (int, error) {
	n, err := m.store.DeleteUser(ctx, userID)
	if err != nil {
		return 0, apperr.Wrap(apperr.Unavailable, fmt.Errorf("session: удаление сессий пользователя: %w", err))
	}
	return n, nil
}

// principal проверяет токен доступа и требует область менеджера: BFF
// клиентского API обслуживает только область клиентов, вход в консоль —
// только область сотрудников (WithRealm).
func (m *Manager) principal(ctx context.Context, t Tokens) (authn.Principal, error) {
	p, err := m.verifier.Verify(ctx, t.Access.Reveal())
	if err != nil {
		return authn.Principal{}, err
	}
	if p.Realm != m.realm {
		return authn.Principal{}, apperr.Wrap(apperr.Unauthenticated, errWrongRealm)
	}
	return p, nil
}

// grantError — вид ошибки обмена кода: отказ поставщика — неверный
// запрос (код подделан, повторён или истёк), прочее — недоступность.
func grantError(err error) error {
	if errors.Is(err, ErrInvalidGrant) {
		return apperr.Wrap(apperr.BadRequest, err)
	}
	return apperr.Wrap(apperr.Unavailable, err)
}
