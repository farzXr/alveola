package idem

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisStore — Store поверх Redis (10a/09, RedisStore): захват — SET NX
// с отметкой «выполняется»; атомарность обязательна, иначе два
// одновременных повтора оба получили бы Proceed.
type RedisStore struct {
	c redis.UniversalClient
}

var _ Store = (*RedisStore)(nil)

// NewRedisStore возвращает хранилище.
func NewRedisStore(c redis.UniversalClient) *RedisStore { return &RedisStore{c: c} }

// record — значение ключа (10a/09, Record).
type record struct {
	State    string      `json:"state"` // in_flight | done
	Method   string      `json:"method"`
	Path     string      `json:"path"`
	BodyHash string      `json:"body_hash"`
	Status   int         `json:"status,omitempty"`
	Header   http.Header `json:"header,omitempty"`
	Body     []byte      `json:"body,omitempty"`
}

const (
	stateInFlight = "in_flight"
	stateDone     = "done"
)

func newRecord(fp Fingerprint) record {
	return record{Method: fp.Method, Path: fp.Path, BodyHash: hex.EncodeToString(fp.BodyHash[:])}
}

func (r record) matches(fp Fingerprint) bool {
	other := newRecord(fp)
	return r.Method == other.Method && r.Path == other.Path && r.BodyHash == other.BodyHash
}

// Reserve — Store.
func (s *RedisStore) Reserve(ctx context.Context, k Key, fp Fingerprint, inFlight time.Duration) (Outcome, *Recorded, error) {
	rec := newRecord(fp)
	rec.State = stateInFlight
	raw, err := json.Marshal(rec)
	if err != nil {
		return 0, nil, err
	}
	// Две попытки: запись, найденная занятой, может истечь до чтения.
	for range 2 {
		ok, err := s.c.SetNX(ctx, k.String(), raw, inFlight).Result()
		if err != nil {
			return 0, nil, err
		}
		if ok {
			return OutcomeProceed, nil, nil
		}
		stored, err := s.c.Get(ctx, k.String()).Bytes()
		if errors.Is(err, redis.Nil) {
			continue
		}
		if err != nil {
			return 0, nil, err
		}
		var have record
		if err := json.Unmarshal(stored, &have); err != nil {
			return 0, nil, fmt.Errorf("idem: запись ключа не разбирается: %w", err)
		}
		switch {
		case !have.matches(fp):
			return OutcomeConflict, nil, nil
		case have.State == stateInFlight:
			return OutcomeInFlight, nil, nil
		default:
			return OutcomeReplay, &Recorded{Status: have.Status, Header: have.Header, Body: have.Body}, nil
		}
	}
	return OutcomeInFlight, nil, nil
}

// Save — Store.
func (s *RedisStore) Save(ctx context.Context, k Key, fp Fingerprint, r Recorded, ttl time.Duration) error {
	rec := newRecord(fp)
	rec.State, rec.Status, rec.Header, rec.Body = stateDone, r.Status, r.Header, r.Body
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.c.Set(ctx, k.String(), raw, ttl).Err()
}

// Release — Store.
func (s *RedisStore) Release(ctx context.Context, k Key) error {
	return s.c.Del(ctx, k.String()).Err()
}
