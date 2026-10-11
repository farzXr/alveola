package jobs

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Имя схемы проверяется до обращения к пулу: клиент не создаётся для
// схемы, которой не может быть у модуля.
func TestNew_RejectsInvalidSchema(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"", "Scheduler", "scheduler.river", `x"; DROP SCHEMA rules; --`} {
		_, err := New(nil, Config{Schema: bad})
		assert.ErrorContains(t, err, "недопустимое имя схемы", bad)
	}
}

type tickArgs struct{}

func (tickArgs) Kind() string { return "test.tick" }

// Every: задание уникально в пределах интервала.
func TestEvery(t *testing.T) {
	t.Parallel()
	j := Every(time.Minute, "test.tick", func() JobArgs { return tickArgs{} })
	require.NotNil(t, j)
}
