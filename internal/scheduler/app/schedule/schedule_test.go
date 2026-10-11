package schedule_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/jobs"
	"alveola/internal/scheduler/app/report"
	"alveola/internal/scheduler/app/schedule"
	"alveola/internal/scheduler/domain"
)

type noopArgs struct{}

func (noopArgs) Kind() string { return "test.noop" }

func args() jobs.JobArgs { return noopArgs{} }

// Перечень проверяется при запуске (10k/03, validateAtStart): имя, его
// уникальность, допустимое расписание и аргументы.
func TestRegistry_Validate(t *testing.T) {
	t.Parallel()
	ok := &schedule.Registry{}
	ok.Register(schedule.Definition{Name: "outbox-cleanup", Schedule: domain.Daily{Hour: 5}, Args: args})
	ok.Register(schedule.Definition{Name: "data-request-scan", Schedule: domain.Every(15 * time.Minute), Args: args})
	require.NoError(t, ok.Validate())
	assert.Equal(t, []report.Job{
		{Name: "outbox-cleanup", Period: 24 * time.Hour},
		{Name: "data-request-scan", Period: 15 * time.Minute},
	}, ok.Jobs())

	for name, defs := range map[string][]schedule.Definition{
		"без имени":        {{Schedule: domain.Daily{}, Args: args}},
		"имя дважды":       {{Name: "a", Schedule: domain.Daily{}, Args: args}, {Name: "a", Schedule: domain.Daily{}, Args: args}},
		"час вне суток":    {{Name: "a", Schedule: domain.Daily{Hour: 25}, Args: args}},
		"нулевой интервал": {{Name: "a", Schedule: domain.Every(0), Args: args}},
		"без расписания":   {{Name: "a", Args: args}},
		"без аргументов":   {{Name: "a", Schedule: domain.Daily{}}},
	} {
		r := &schedule.Registry{}
		for _, d := range defs {
			r.Register(d)
		}
		assert.Error(t, r.Validate(), name)
	}
}
