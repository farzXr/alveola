package session_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/app/session"
	"alveola/internal/gateway/app/session/mocks"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
)

type deps struct {
	store    *mocks.Store
	oidc     *mocks.OIDC
	verifier *mocks.Verifier
	clock    *clock.Fake
	m        *session.Manager
}

func newDeps(t *testing.T) deps {
	t.Helper()
	d := deps{
		store: mocks.NewStore(t), oidc: mocks.NewOIDC(t), verifier: mocks.NewVerifier(t),
		clock: clock.NewFake(time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)),
	}
	d.m = session.NewManager(d.store, d.oidc, d.verifier, d.clock, 8*time.Hour, slog.New(slog.DiscardHandler))
	return d
}

// Вход: state, nonce и проверочный код остаются на сервере; в адрес
// входа уходит только хеш проверочного кода (S256).
func TestBeginLogin_StoresAuthRequest(t *testing.T) {
	t.Parallel()
	d := newDeps(t)
	var saved session.AuthRequest
	d.store.EXPECT().SaveAuthRequest(mock.Anything, mock.Anything, 10*time.Minute).
		RunAndReturn(func(_ context.Context, r session.AuthRequest, _ time.Duration) error {
			saved = r
			return nil
		}).Once()
	d.oidc.EXPECT().AuthCodeURL(mock.Anything, mock.Anything, mock.Anything, mock.Anything, "corp").
		RunAndReturn(func(_ context.Context, state, nonce, challenge, _ string) (string, error) {
			assert.Equal(t, saved.State, state)
			assert.Equal(t, saved.Nonce, nonce)
			sum := sha256.Sum256([]byte(saved.Verifier.Reveal()))
			assert.Equal(t, base64.RawURLEncoding.EncodeToString(sum[:]), challenge, "PKCE S256")
			return "https://kc/auth?state=" + state, nil
		}).Once()

	u, err := d.m.BeginLogin(t.Context(), "/devices?site=1", "corp")
	require.NoError(t, err)
	assert.Equal(t, "https://kc/auth?state="+saved.State, u)
	assert.Equal(t, "/devices?site=1", saved.ReturnTo)
	assert.Len(t, saved.State, 43, "256 бит в base64url")
	assert.NotEqual(t, saved.State, saved.Nonce)
}

// Путь возврата — только относительный: иначе вход стал бы открытым
// перенаправлением на чужой сайт.
func TestBeginLogin_RejectsForeignReturnTo(t *testing.T) {
	t.Parallel()
	d := newDeps(t)
	for _, rt := range []string{"https://evil.example/", "//evil.example/", `/\evil.example`, "devices"} {
		_, err := d.m.BeginLogin(t.Context(), rt, "")
		assert.True(t, apperr.Is(err, apperr.BadRequest), rt)
	}
}

func principal(user, tenant uuid.UUID) authn.Principal {
	return authn.Principal{Realm: authn.RealmClient, UserID: user, Subject: user.String(), TenantID: tenant}
}

func tokens(suffix string, exp time.Time) session.Tokens {
	return session.Tokens{
		Access: config.Secret("access-" + suffix), Refresh: config.Secret("refresh-" + suffix),
		ID: config.Secret("id-" + suffix), Expiry: exp,
	}
}

// Возврат: одноразовый state, обмен кода с проверочным кодом и nonce
// запроса, новая сессия со случайным идентификатором и токеном CSRF.
func TestCompleteLogin_CreatesSession(t *testing.T) {
	t.Parallel()
	d := newDeps(t)
	user, tenant := uuid.New(), uuid.New()
	req := session.AuthRequest{State: "st", Nonce: "nn", Verifier: "ver", ReturnTo: "/alerts"}
	d.store.EXPECT().TakeAuthRequest(mock.Anything, "st").Return(req, nil).Once()
	tok := tokens("1", d.clock.Now().Add(5*time.Minute))
	d.oidc.EXPECT().Exchange(mock.Anything, "code", config.Secret("ver"), "nn").Return(tok, nil).Once()
	d.verifier.EXPECT().Verify(mock.Anything, "access-1").Return(principal(user, tenant), nil).Once()
	var saved session.Session
	d.store.EXPECT().Save(mock.Anything, mock.Anything, 8*time.Hour).
		RunAndReturn(func(_ context.Context, s session.Session, _ time.Duration) error {
			saved = s
			return nil
		}).Once()

	s, p, returnTo, err := d.m.CompleteLogin(t.Context(), "code", "st")
	require.NoError(t, err)
	assert.Equal(t, "/alerts", returnTo)
	assert.Equal(t, user, p.UserID)
	assert.Equal(t, saved, s)
	assert.Equal(t, user, s.UserID)
	assert.Equal(t, tenant, s.TenantID)
	assert.Len(t, s.ID, 43)
	assert.Len(t, s.CSRFToken, 43)
	assert.NotEqual(t, s.ID, s.CSRFToken)
	assert.Equal(t, tok, s.Tokens)
}

func TestCompleteLogin_Rejections(t *testing.T) {
	t.Parallel()
	t.Run("неизвестный или использованный state", func(t *testing.T) {
		t.Parallel()
		d := newDeps(t)
		d.store.EXPECT().TakeAuthRequest(mock.Anything, "st").Return(session.AuthRequest{}, session.ErrNotFound).Once()
		_, _, _, err := d.m.CompleteLogin(t.Context(), "code", "st")
		assert.True(t, apperr.Is(err, apperr.BadRequest))
	})
	t.Run("код отвергнут поставщиком", func(t *testing.T) {
		t.Parallel()
		d := newDeps(t)
		d.store.EXPECT().TakeAuthRequest(mock.Anything, "st").Return(session.AuthRequest{State: "st", Nonce: "n"}, nil).Once()
		d.oidc.EXPECT().Exchange(mock.Anything, "code", mock.Anything, "n").
			Return(session.Tokens{}, fmt.Errorf("%w: invalid_grant", session.ErrInvalidGrant)).Once()
		_, _, _, err := d.m.CompleteLogin(t.Context(), "code", "st")
		assert.True(t, apperr.Is(err, apperr.BadRequest))
	})
	t.Run("поставщик недоступен", func(t *testing.T) {
		t.Parallel()
		d := newDeps(t)
		d.store.EXPECT().TakeAuthRequest(mock.Anything, "st").Return(session.AuthRequest{State: "st"}, nil).Once()
		d.oidc.EXPECT().Exchange(mock.Anything, "code", mock.Anything, mock.Anything).
			Return(session.Tokens{}, errors.New("connection refused")).Once()
		_, _, _, err := d.m.CompleteLogin(t.Context(), "code", "st")
		assert.True(t, apperr.Is(err, apperr.Unavailable))
	})
	t.Run("токен не области клиентов", func(t *testing.T) {
		t.Parallel()
		d := newDeps(t)
		d.store.EXPECT().TakeAuthRequest(mock.Anything, "st").Return(session.AuthRequest{State: "st"}, nil).Once()
		d.oidc.EXPECT().Exchange(mock.Anything, "code", mock.Anything, mock.Anything).
			Return(tokens("x", d.clock.Now().Add(time.Minute)), nil).Once()
		d.verifier.EXPECT().Verify(mock.Anything, "access-x").
			Return(authn.Principal{Realm: authn.RealmPlatform, UserID: uuid.New()}, nil).Once()
		_, _, _, err := d.m.CompleteLogin(t.Context(), "code", "st")
		assert.True(t, apperr.Is(err, apperr.Unauthenticated))
	})
}

// Менеджер консоли поддержки (WithRealm(RealmPlatform), R1.4.1)
// принимает только токены области сотрудников: токен области клиентов
// после обмена кода — отказ входа без сессии.
func TestCompleteLogin_PlatformRealm(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		realm authn.Realm
		ok    bool
	}{
		"сотрудник":        {authn.RealmPlatform, true},
		"область клиентов": {authn.RealmClient, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDeps(t)
			m := session.NewManager(d.store, d.oidc, d.verifier, d.clock, time.Hour, slog.New(slog.DiscardHandler),
				session.WithRealm(authn.RealmPlatform))
			d.store.EXPECT().TakeAuthRequest(mock.Anything, "st").Return(session.AuthRequest{State: "st", ReturnTo: "/"}, nil).Once()
			d.oidc.EXPECT().Exchange(mock.Anything, "code", mock.Anything, mock.Anything).
				Return(tokens("x", d.clock.Now().Add(time.Minute)), nil).Once()
			d.verifier.EXPECT().Verify(mock.Anything, "access-x").
				Return(authn.Principal{Realm: tc.realm, UserID: uuid.New(), Subject: "operator"}, nil).Once()
			if tc.ok {
				d.store.EXPECT().Save(mock.Anything, mock.Anything, time.Hour).Return(nil).Once()
			}
			_, p, _, err := m.CompleteLogin(t.Context(), "code", "st")
			if !tc.ok {
				assert.True(t, apperr.Is(err, apperr.Unauthenticated))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, authn.RealmPlatform, p.Realm)
		})
	}
}

// Действующий токен доступа не обновляется; истекающий в ближайшие 30 с —
// обновляется, сессия перезаписывается без продления, организация — из
// нового токена.
func TestResolve(t *testing.T) {
	t.Parallel()
	user, tenant := uuid.New(), uuid.New()
	t.Run("действующий токен", func(t *testing.T) {
		t.Parallel()
		d := newDeps(t)
		s := session.Session{ID: "sid", UserID: user, Tokens: tokens("1", d.clock.Now().Add(time.Minute))}
		d.store.EXPECT().Get(mock.Anything, "sid").Return(s, nil).Once()
		d.verifier.EXPECT().Verify(mock.Anything, "access-1").Return(principal(user, uuid.Nil), nil).Once()
		got, p, err := d.m.Resolve(t.Context(), "sid")
		require.NoError(t, err)
		assert.Equal(t, s, got)
		assert.Equal(t, user, p.UserID)
	})
	t.Run("истекающий токен обновляется", func(t *testing.T) {
		t.Parallel()
		d := newDeps(t)
		s := session.Session{ID: "sid", UserID: user, Tokens: tokens("1", d.clock.Now().Add(20*time.Second))}
		d.store.EXPECT().Get(mock.Anything, "sid").Return(s, nil).Once()
		fresh := tokens("2", d.clock.Now().Add(5*time.Minute))
		fresh.ID = ""
		d.oidc.EXPECT().Refresh(mock.Anything, config.Secret("refresh-1")).Return(fresh, nil).Once()
		d.verifier.EXPECT().Verify(mock.Anything, "access-2").Return(principal(user, tenant), nil).Once()
		d.store.EXPECT().Update(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, u session.Session) error {
			assert.Equal(t, config.Secret("access-2"), u.Tokens.Access)
			assert.Equal(t, config.Secret("id-1"), u.Tokens.ID, "прежний токен идентификации сохраняется для выхода")
			assert.Equal(t, tenant, u.TenantID, "организация — из нового токена")
			return nil
		}).Once()
		got, p, err := d.m.Resolve(t.Context(), "sid")
		require.NoError(t, err)
		assert.Equal(t, tenant, got.TenantID)
		assert.Equal(t, tenant, p.TenantID)
	})
	t.Run("обновление отвергнуто — сессия удаляется", func(t *testing.T) {
		t.Parallel()
		d := newDeps(t)
		s := session.Session{ID: "sid", UserID: user, Tokens: tokens("1", d.clock.Now().Add(-time.Minute))}
		d.store.EXPECT().Get(mock.Anything, "sid").Return(s, nil).Once()
		d.oidc.EXPECT().Refresh(mock.Anything, config.Secret("refresh-1")).Return(session.Tokens{}, session.ErrInvalidGrant).Once()
		d.store.EXPECT().Delete(mock.Anything, "sid").Return(nil).Once()
		_, _, err := d.m.Resolve(t.Context(), "sid")
		assert.True(t, apperr.Is(err, apperr.Unauthenticated))
	})
	t.Run("сессии нет", func(t *testing.T) {
		t.Parallel()
		d := newDeps(t)
		d.store.EXPECT().Get(mock.Anything, "sid").Return(session.Session{}, session.ErrNotFound).Once()
		_, _, err := d.m.Resolve(t.Context(), "sid")
		assert.True(t, apperr.Is(err, apperr.Unauthenticated))
	})
	t.Run("хранилище недоступно", func(t *testing.T) {
		t.Parallel()
		d := newDeps(t)
		d.store.EXPECT().Get(mock.Anything, "sid").Return(session.Session{}, errors.New("dial tcp")).Once()
		_, _, err := d.m.Resolve(t.Context(), "sid")
		assert.True(t, apperr.Is(err, apperr.Unavailable))
	})
}

// Выход: серверная сессия удаляется в любом случае; отказ Keycloak выход
// не отменяет.
func TestEnd(t *testing.T) {
	t.Parallel()
	d := newDeps(t)
	s := session.Session{ID: "sid", Tokens: tokens("1", d.clock.Now())}
	d.store.EXPECT().Delete(mock.Anything, "sid").Return(nil).Once()
	d.oidc.EXPECT().Logout(mock.Anything, config.Secret("refresh-1")).Return(errors.New("keycloak недоступен")).Once()
	require.NoError(t, d.m.End(t.Context(), s))
}

// TC-NFR-SEC4-03: вывод сессии всеми способами — fmt (%v, %+v, %#v),
// JSON, структурированный журнал — не содержит значения токенов (10a/03,
// Secret).
func TestSession_TokensNeverPrinted(t *testing.T) {
	t.Parallel()
	s := session.Session{ID: "sid", Tokens: tokens("секрет", time.Now())}
	var log bytes.Buffer
	slog.New(slog.NewJSONHandler(&log, nil)).Info("сессия", "session", s)
	raw, err := json.Marshal(s)
	require.NoError(t, err)
	for _, out := range []string{
		fmt.Sprintf("%v", s), fmt.Sprintf("%+v", s), fmt.Sprintf("%#v", s), string(raw), log.String(),
	} {
		assert.NotContains(t, out, "секрет")
	}
}
