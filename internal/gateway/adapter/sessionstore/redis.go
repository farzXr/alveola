// Package sessionstore — хранилище серверных сессий BFF и запросов
// авторизации в Redis (10a/03-bff-session-manager.puml, RedisStore;
// 13a-technology-stack.md, раздел 11.5).
//
// Токены хранятся зашифрованными ключом платформы (platform/crypto,
// crypto.master_key) с привязкой к ключу записи: снимок или журнал Redis
// токенов не раскрывает, а шифротекст, перенесённый в чужую запись, не
// расшифровывается.
package sessionstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"alveola/internal/gateway/app/session"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
)

// Префиксы ключей. Пространство alveola: общий Redis используют и другие
// роли (идемпотентность, ограничение частоты, R0.4.3+).
const (
	sessionPrefix = "alveola:session:"
	userPrefix    = "alveola:user-sessions:"
	authReqPrefix = "alveola:authreq:"
)

// RedisStore — session.Store поверх Redis.
type RedisStore struct {
	c      redis.UniversalClient
	cipher *crypto.Cipher
}

var _ session.Store = (*RedisStore)(nil)

// New возвращает хранилище.
func New(c redis.UniversalClient, cipher *crypto.Cipher) *RedisStore {
	return &RedisStore{c: c, cipher: cipher}
}

// sessionRecord — значение ключа сессии.
type sessionRecord struct {
	UserID        uuid.UUID `json:"uid"`
	TenantID      uuid.UUID `json:"tid"`
	EmailVerified bool      `json:"ev"`
	Access        []byte    `json:"at"`
	Refresh       []byte    `json:"rt"`
	IDToken       []byte    `json:"it"`
	// Expiry — истечение токена доступа, миллисекунды UTC.
	Expiry    int64  `json:"exp"`
	CSRFToken string `json:"csrf"`
	CreatedAt int64  `json:"created"`
}

type authRequestRecord struct {
	Nonce     string `json:"nonce"`
	Verifier  []byte `json:"verifier"`
	ReturnTo  string `json:"return_to"`
	CreatedAt int64  `json:"created"`
}

// SaveAuthRequest — session.Store.
func (s *RedisStore) SaveAuthRequest(ctx context.Context, r session.AuthRequest, ttl time.Duration) error {
	verifier, err := s.seal(r.Verifier, authReqPrefix+r.State)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(authRequestRecord{
		Nonce: r.Nonce, Verifier: verifier, ReturnTo: r.ReturnTo, CreatedAt: r.CreatedAt.UnixMilli(),
	})
	if err != nil {
		return err
	}
	return s.c.Set(ctx, authReqPrefix+r.State, raw, ttl).Err()
}

// TakeAuthRequest — session.Store. GETDEL атомарен: два возврата с одним
// state не получат запрос оба.
func (s *RedisStore) TakeAuthRequest(ctx context.Context, state string) (session.AuthRequest, error) {
	raw, err := s.c.GetDel(ctx, authReqPrefix+state).Bytes()
	if errors.Is(err, redis.Nil) {
		return session.AuthRequest{}, session.ErrNotFound
	}
	if err != nil {
		return session.AuthRequest{}, err
	}
	var rec authRequestRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return session.AuthRequest{}, fmt.Errorf("sessionstore: запрос авторизации не разбирается: %w", err)
	}
	verifier, err := s.open(rec.Verifier, authReqPrefix+state)
	if err != nil {
		return session.AuthRequest{}, err
	}
	return session.AuthRequest{
		State: state, Nonce: rec.Nonce, Verifier: verifier, ReturnTo: rec.ReturnTo,
		CreatedAt: time.UnixMilli(rec.CreatedAt).UTC(),
	}, nil
}

// Save — session.Store: запись сессии и её идентификатор в перечне сессий
// пользователя (для DeleteUser) — одной транзакцией.
func (s *RedisStore) Save(ctx context.Context, sess session.Session, ttl time.Duration) error {
	raw, err := s.encode(sess)
	if err != nil {
		return err
	}
	_, err = s.c.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.Set(ctx, sessionPrefix+sess.ID, raw, ttl)
		p.SAdd(ctx, userPrefix+sess.UserID.String(), sess.ID)
		p.Expire(ctx, userPrefix+sess.UserID.String(), ttl)
		return nil
	})
	return err
}

// Update — session.Store: SET XX KEEPTTL — запись перезаписывается,
// только если она есть, и срок не продлевается.
func (s *RedisStore) Update(ctx context.Context, sess session.Session) error {
	raw, err := s.encode(sess)
	if err != nil {
		return err
	}
	err = s.c.SetArgs(ctx, sessionPrefix+sess.ID, raw, redis.SetArgs{Mode: "XX", KeepTTL: true}).Err()
	if errors.Is(err, redis.Nil) {
		return session.ErrNotFound
	}
	return err
}

// Get — session.Store.
func (s *RedisStore) Get(ctx context.Context, id string) (session.Session, error) {
	raw, err := s.c.Get(ctx, sessionPrefix+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return session.Session{}, session.ErrNotFound
	}
	if err != nil {
		return session.Session{}, err
	}
	var rec sessionRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return session.Session{}, fmt.Errorf("sessionstore: сессия не разбирается: %w", err)
	}
	aad := sessionPrefix + id
	access, err := s.open(rec.Access, aad)
	if err != nil {
		return session.Session{}, err
	}
	refresh, err := s.open(rec.Refresh, aad)
	if err != nil {
		return session.Session{}, err
	}
	idToken, err := s.open(rec.IDToken, aad)
	if err != nil {
		return session.Session{}, err
	}
	return session.Session{
		ID: id, UserID: rec.UserID, TenantID: rec.TenantID, EmailVerified: rec.EmailVerified,
		Tokens: session.Tokens{
			Access: access, Refresh: refresh, ID: idToken,
			Expiry: time.UnixMilli(rec.Expiry).UTC(),
		},
		CSRFToken: rec.CSRFToken,
		CreatedAt: time.UnixMilli(rec.CreatedAt).UTC(),
	}, nil
}

// Delete — session.Store. Идентификатор в перечне пользователя остаётся
// до истечения перечня: DeleteUser по нему ничего не удалит.
func (s *RedisStore) Delete(ctx context.Context, id string) error {
	return s.c.Del(ctx, sessionPrefix+id).Err()
}

// DeleteUser — session.Store.
func (s *RedisStore) DeleteUser(ctx context.Context, userID uuid.UUID) (int, error) {
	key := userPrefix + userID.String()
	ids, err := s.c.SMembers(ctx, key).Result()
	if err != nil {
		return 0, err
	}
	keys := make([]string, 0, len(ids)+1)
	for _, id := range ids {
		keys = append(keys, sessionPrefix+id)
	}
	var n int64
	if len(keys) > 0 {
		if n, err = s.c.Del(ctx, keys...).Result(); err != nil {
			return 0, err
		}
	}
	if err := s.c.Del(ctx, key).Err(); err != nil {
		return 0, err
	}
	return int(n), nil
}

func (s *RedisStore) encode(sess session.Session) ([]byte, error) {
	aad := sessionPrefix + sess.ID
	access, err := s.seal(sess.Tokens.Access, aad)
	if err != nil {
		return nil, err
	}
	refresh, err := s.seal(sess.Tokens.Refresh, aad)
	if err != nil {
		return nil, err
	}
	idToken, err := s.seal(sess.Tokens.ID, aad)
	if err != nil {
		return nil, err
	}
	return json.Marshal(sessionRecord{
		UserID: sess.UserID, TenantID: sess.TenantID, EmailVerified: sess.EmailVerified,
		Access: access, Refresh: refresh, IDToken: idToken,
		Expiry: sess.Tokens.Expiry.UnixMilli(), CSRFToken: sess.CSRFToken,
		CreatedAt: sess.CreatedAt.UnixMilli(),
	})
}

func (s *RedisStore) seal(v config.Secret, aad string) ([]byte, error) {
	out, err := s.cipher.Seal([]byte(v.Reveal()), []byte(aad))
	if err != nil {
		return nil, fmt.Errorf("sessionstore: шифрование: %w", err)
	}
	return out, nil
}

func (s *RedisStore) open(b []byte, aad string) (config.Secret, error) {
	out, err := s.cipher.Open(b, []byte(aad))
	if err != nil {
		return "", fmt.Errorf("sessionstore: расшифровка: %w", err)
	}
	return config.Secret(out), nil
}
