// Package session — серверная сессия веб-клиента (BFF; C4 L4
// 10a/03-bff-session-manager.puml; схема bffSession контракта; US-103).
//
// Смысл BFF: токены не покидают периметр. Браузер получает только
// идентификатор сессии в HttpOnly-куке __Host-sid; токены доступа,
// обновления и идентификации хранятся в Redis (зашифрованными, адаптер
// sessionstore), и Gateway подставляет субъекта запроса из них. Токен,
// доступный JavaScript, превращал бы любую межсайтовую инъекцию скрипта
// в полную компрометацию сессии.
package session

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"time"

	"github.com/google/uuid"

	"alveola/internal/platform/authn"
	"alveola/internal/platform/config"
)

// Session — серверная сессия.
type Session struct {
	// ID — случайные 256 бит (base64url), не производные от user_id:
	// предсказуемый идентификатор сессии — угон без межсайтового скрипта.
	ID string
	// UserID — sub токена (идентификатор учётной записи Keycloak).
	UserID uuid.UUID
	// TenantID — организация из токена на момент последнего обновления;
	// uuid.Nil — пользователь ещё без организации.
	TenantID uuid.UUID
	// EmailVerified — адрес подтверждён по токену последнего обновления
	// (R0.4.3: смена признака — повод сверить профиль).
	EmailVerified bool
	// Tokens — токены поставщика идентичности. Только на сервере.
	Tokens Tokens
	// CSRFToken — значение двойной отправки: кука __Host-csrf и заголовок
	// X-CSRF-Token изменяющего запроса обязаны совпадать с ним.
	CSRFToken string
	// CreatedAt — момент входа; срок сессии отсчитывается от него.
	CreatedAt time.Time
}

// Tokens — ответ поставщика идентичности. Значения — config.Secret: тип
// маскирует их при любом способе вывода (журнал, JSON, %#v; 10a/03,
// Secret, TC-NFR-SEC4-03).
type Tokens struct {
	Access  config.Secret
	Refresh config.Secret
	ID      config.Secret
	// Expiry — истечение токена доступа.
	Expiry time.Time
}

// AuthRequest — параметры запроса авторизации, хранимые на сервере между
// перенаправлением к поставщику и возвратом (10a/03, authRequestRule):
// state сверяет, что возврат относится к запросу этого браузера; nonce —
// что токен выпущен для этого запроса; проверочный код PKCE — что код
// авторизации предъявляет тот, кто его запросил. В куке их хранить
// нельзя: значение, присланное клиентом, проверяло бы само себя.
type AuthRequest struct {
	State    string
	Nonce    string
	Verifier config.Secret
	// ReturnTo — относительный путь возврата после входа.
	ReturnTo  string
	CreatedAt time.Time
}

// Store — хранилище сессий и запросов авторизации (исходящий порт;
// реализация — internal/gateway/adapter/sessionstore, Redis).
type Store interface {
	// SaveAuthRequest сохраняет запрос авторизации на ttl.
	SaveAuthRequest(ctx context.Context, r AuthRequest, ttl time.Duration) error
	// TakeAuthRequest возвращает и УДАЛЯЕТ запрос авторизации:
	// повторное предъявление того же state отклоняется. Нет запроса —
	// ErrNotFound.
	TakeAuthRequest(ctx context.Context, state string) (AuthRequest, error)
	// Save сохраняет новую сессию на ttl.
	Save(ctx context.Context, s Session, ttl time.Duration) error
	// Update перезаписывает сессию, не продлевая её срок (после
	// обновления токенов); сессии нет — ErrNotFound.
	Update(ctx context.Context, s Session) error
	// Get возвращает сессию; нет или истекла — ErrNotFound.
	Get(ctx context.Context, id string) (Session, error)
	// Delete удаляет сессию; отсутствующая — не ошибка.
	Delete(ctx context.Context, id string) error
	// DeleteUser удаляет все сессии пользователя (смена роли, исключение
	// участника — 10a/03, invalidationRule) и возвращает их число.
	DeleteUser(ctx context.Context, userID uuid.UUID) (int, error)
}

// ErrNotFound — сессии либо запроса авторизации нет (истёк, удалён,
// использован).
var ErrNotFound = errors.New("session: не найдено")

// OIDC — обмен с поставщиком идентичности внутри периметра (исходящий
// порт; реализация — internal/gateway/adapter/oidcclient, Keycloak).
type OIDC interface {
	// AuthCodeURL — адрес запроса авторизации с PKCE (S256). idpHint —
	// псевдоним корпоративного IdP (параметр idpAlias, FR-3); пусто —
	// управляемая область.
	AuthCodeURL(ctx context.Context, state, nonce, challenge, idpHint string) (string, error)
	// Exchange обменивает код авторизации на токены и проверяет токен
	// идентификации (подпись, адресат, nonce). Отказ поставщика в коде —
	// ErrInvalidGrant.
	Exchange(ctx context.Context, code string, verifier config.Secret, nonce string) (Tokens, error)
	// Refresh обновляет токены. Отказ поставщика (сессия в Keycloak
	// завершена или истекла) — ErrInvalidGrant.
	Refresh(ctx context.Context, refresh config.Secret) (Tokens, error)
	// Logout завершает сессию в Keycloak по токену обновления.
	Logout(ctx context.Context, refresh config.Secret) error
}

// ErrInvalidGrant — поставщик отверг код авторизации либо токен
// обновления: нужен новый вход.
var ErrInvalidGrant = errors.New("session: поставщик идентичности отверг код или токен обновления")

// Verifier — проверка токена доступа и разбор субъекта
// (authn.Authenticator).
type Verifier interface {
	Verify(ctx context.Context, raw string) (authn.Principal, error)
}

// randomToken — 256 случайных бит в base64url без дополнения.
func randomToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

type sessionKey struct{}

// WithSession помещает сессию запроса в контекст (Middleware).
func WithSession(ctx context.Context, s Session) context.Context {
	return context.WithValue(ctx, sessionKey{}, s)
}

// FromContext — сессия запроса; false — запрос аутентифицирован токеном
// в заголовке либо не аутентифицирован вовсе.
func FromContext(ctx context.Context) (Session, bool) {
	s, ok := ctx.Value(sessionKey{}).(Session)
	return s, ok
}
