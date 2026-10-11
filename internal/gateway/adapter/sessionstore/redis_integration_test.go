//go:build integration

package sessionstore_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/sessionstore"
	"alveola/internal/gateway/app/session"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

func newStore(t *testing.T) (*sessionstore.RedisStore, *redis.Client) {
	t.Helper()
	c := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, c.Close()) })
	cipher, err := crypto.New([]byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)
	return sessionstore.New(c, cipher), c
}

// Сессия сохраняется и читается без потерь; в Redis токены лежат
// зашифрованными — ни одно значение ключей не содержит токена открытым
// текстом.
func TestRedisStore_SessionRoundTrip(t *testing.T) {
	t.Parallel()
	s, c := newStore(t)
	ctx := t.Context()
	exp := time.Now().Add(5 * time.Minute).UTC().Truncate(time.Millisecond)
	sess := session.Session{
		ID: "sid-" + uuid.NewString(), UserID: uuid.New(), TenantID: uuid.New(), CSRFToken: "csrf",
		Tokens:    session.Tokens{Access: "eyJ-access-открытый", Refresh: "eyJ-refresh-открытый", ID: "eyJ-id-открытый", Expiry: exp},
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond),
	}
	require.NoError(t, s.Save(ctx, sess, time.Hour))
	got, err := s.Get(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, sess, got)

	keys, err := c.Keys(ctx, "*").Result()
	require.NoError(t, err)
	require.NotEmpty(t, keys)
	for _, k := range keys {
		if strings.HasPrefix(k, "alveola:user-sessions:") {
			continue
		}
		raw, err := c.Get(ctx, k).Result()
		require.NoError(t, err)
		assert.NotContains(t, raw, "открытый", "токены в Redis зашифрованы")
	}
	ttl, err := c.TTL(ctx, "alveola:session:"+sess.ID).Result()
	require.NoError(t, err)
	assert.InDelta(t, time.Hour.Seconds(), ttl.Seconds(), 5)
}

// Обновление не продлевает срок; обновить удалённую сессию нельзя.
func TestRedisStore_UpdateKeepsTTL(t *testing.T) {
	t.Parallel()
	s, c := newStore(t)
	ctx := t.Context()
	sess := session.Session{ID: "sid-" + uuid.NewString(), UserID: uuid.New(), Tokens: session.Tokens{Access: "a"}}
	require.NoError(t, s.Save(ctx, sess, time.Minute))
	sess.Tokens.Access = config.Secret("b")
	require.NoError(t, s.Update(ctx, sess))
	got, err := s.Get(ctx, sess.ID)
	require.NoError(t, err)
	assert.Equal(t, config.Secret("b"), got.Tokens.Access)
	ttl, err := c.TTL(ctx, "alveola:session:"+sess.ID).Result()
	require.NoError(t, err)
	assert.LessOrEqual(t, ttl, time.Minute, "срок не продлён")

	require.NoError(t, s.Delete(ctx, sess.ID))
	assert.ErrorIs(t, s.Update(ctx, sess), session.ErrNotFound)
	_, err = s.Get(ctx, sess.ID)
	assert.ErrorIs(t, err, session.ErrNotFound)
}

// Запрос авторизации выдаётся один раз: повторный возврат с тем же state
// его не находит.
func TestRedisStore_AuthRequestIsOneTime(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	req := session.AuthRequest{State: "st-" + uuid.NewString(), Nonce: "n", Verifier: "v", ReturnTo: "/x",
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond)}
	require.NoError(t, s.SaveAuthRequest(ctx, req, time.Minute))
	got, err := s.TakeAuthRequest(ctx, req.State)
	require.NoError(t, err)
	assert.Equal(t, req, got)
	_, err = s.TakeAuthRequest(ctx, req.State)
	assert.ErrorIs(t, err, session.ErrNotFound)
}

// Все сессии пользователя удаляются разом (смена роли, исключение — R0.4.8);
// сессии другого пользователя не затрагиваются.
func TestRedisStore_DeleteUser(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	user, other := uuid.New(), uuid.New()
	for i, u := range []uuid.UUID{user, user, other} {
		require.NoError(t, s.Save(ctx, session.Session{ID: "sid-" + uuid.NewString() + "-" + string(rune('a'+i)), UserID: u}, time.Hour))
	}
	n, err := s.DeleteUser(ctx, user)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	n, err = s.DeleteUser(ctx, other)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}
