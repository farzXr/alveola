package cache

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"alveola/internal/device/runtime/app/commands"
)

// pendingKey — множество устройств с недоставленными командами (R1.2.3):
// признак живости каждого устройства раз в 30 с спрашивает его, а не
// PostgreSQL. Множество исчезает вместе с данными хранилища и
// засевается из базы вместе с индексом обхода (commands.RestoreMarks).
const pendingKey = "runtime:commands:pending"

// CommandMarks — commands.Marks на Redis.
type CommandMarks struct {
	c redis.UniversalClient
}

var _ commands.Marks = (*CommandMarks)(nil)

// NewCommandMarks возвращает отметки.
func NewCommandMarks(c redis.UniversalClient) *CommandMarks { return &CommandMarks{c: c} }

// Mark — commands.Marks.
func (m *CommandMarks) Mark(ctx context.Context, ids ...uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	members := make([]any, len(ids))
	for i, id := range ids {
		members[i] = id.String()
	}
	if err := m.c.SAdd(ctx, pendingKey, members...).Err(); err != nil {
		return fmt.Errorf("runtime: отметка недоставленных команд в Redis: %w", err)
	}
	return nil
}

// Unmark — commands.Marks.
func (m *CommandMarks) Unmark(ctx context.Context, id uuid.UUID) error {
	if err := m.c.SRem(ctx, pendingKey, id.String()).Err(); err != nil {
		return fmt.Errorf("runtime: снятие отметки команд в Redis: %w", err)
	}
	return nil
}

// Marked — commands.Marks.
func (m *CommandMarks) Marked(ctx context.Context, id uuid.UUID) (bool, error) {
	ok, err := m.c.SIsMember(ctx, pendingKey, id.String()).Result()
	if err != nil {
		return false, fmt.Errorf("runtime: отметка недоставленных команд в Redis: %w", err)
	}
	return ok, nil
}
