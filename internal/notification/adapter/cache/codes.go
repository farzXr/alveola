// Package cache — исходящий адаптер модуля notification к Redis: коды
// подтверждения контактных каналов (C4 L4 10d/13, Verifier.CodeStore).
package cache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"alveola/internal/notification/app/channels"
)

// prefix — пространство имён кодов в Redis.
const prefix = "notification:channel-code:"

// Codes — коды подтверждения каналов в Redis. Хранится имитовставка кода
// (её считает channels.Manager), а не код: снимок Redis кода не
// раскрывает. Срок действия — срок жизни ключа: просроченный код
// исчезает сам, и одноразовость обеспечивает удаление после успеха.
type Codes struct {
	rdb redis.UniversalClient
}

var _ channels.Codes = (*Codes)(nil)

// NewCodes — хранилище над клиентом Redis.
func NewCodes(rdb redis.UniversalClient) *Codes { return &Codes{rdb: rdb} }

// Put сохраняет имитовставку кода канала со сроком ttl; прежний код
// канала заменяется — действует только последний отправленный.
func (c *Codes) Put(ctx context.Context, channelID uuid.UUID, codeMAC []byte, ttl time.Duration) error {
	if err := c.rdb.Set(ctx, prefix+channelID.String(), codeMAC, ttl).Err(); err != nil {
		return fmt.Errorf("notification: запись кода подтверждения: %w", err)
	}
	return nil
}

// Get — имитовставка действующего кода канала; ok = false — кода нет.
func (c *Codes) Get(ctx context.Context, channelID uuid.UUID) ([]byte, bool, error) {
	v, err := c.rdb.Get(ctx, prefix+channelID.String()).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("notification: чтение кода подтверждения: %w", err)
	}
	return v, true, nil
}

// Delete удаляет код канала (код одноразовый).
func (c *Codes) Delete(ctx context.Context, channelID uuid.UUID) error {
	if err := c.rdb.Del(ctx, prefix+channelID.String()).Err(); err != nil {
		return fmt.Errorf("notification: удаление кода подтверждения: %w", err)
	}
	return nil
}
