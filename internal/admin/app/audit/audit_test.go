package audit

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func validEntry() Entry {
	return Entry{
		AuditID:    uuid.New(),
		TenantID:   uuid.New(),
		Actor:      Actor{Type: ActorPlatformOperator, ID: "op-1"},
		Action:     "TENANT_BLOCKED",
		TargetType: "tenant",
		TargetID:   "t-1",
		ReasonCode: "NON_PAYMENT",
		Phase:      PhaseSingle,
		Outcome:    OutcomeSucceeded,
		OccurredAt: time.Now(),
	}
}

func TestEntry_Validate(t *testing.T) {
	t.Parallel()
	corr := uuid.New()
	cases := []struct {
		name  string
		edit  func(*Entry)
		valid bool
	}{
		{"однофазная запись", func(*Entry) {}, true},
		{"уровень платформы без организации", func(e *Entry) { e.TenantID = uuid.Nil }, true},
		{"начало без исхода", func(e *Entry) { e.Phase, e.Outcome, e.CorrelationID = PhaseBegin, "", corr }, true},
		{"завершение с исходом", func(e *Entry) { e.Phase, e.Outcome, e.CorrelationID = PhaseComplete, OutcomeFailed, corr }, true},
		{"нет audit_id", func(e *Entry) { e.AuditID = uuid.Nil }, false},
		{"неизвестный тип субъекта", func(e *Entry) { e.Actor.Type = "ROBOT" }, false},
		{"нет субъекта", func(e *Entry) { e.Actor.ID = "" }, false},
		{"нет кода основания", func(e *Entry) { e.ReasonCode = "" }, false},
		{"начало с исходом", func(e *Entry) { e.Phase, e.CorrelationID = PhaseBegin, corr }, false},
		{"однофазная без исхода", func(e *Entry) { e.Outcome = "" }, false},
		{"двухфазная без correlation_id", func(e *Entry) { e.Phase = PhaseComplete }, false},
		{"неизвестная фаза", func(e *Entry) { e.Phase = "RETRY" }, false},
		{"нет времени", func(e *Entry) { e.OccurredAt = time.Time{} }, false},
	}
	for _, tc := range cases {
		e := validEntry()
		tc.edit(&e)
		err := e.Validate()
		if tc.valid {
			assert.NoError(t, err, tc.name)
		} else {
			assert.ErrorIs(t, err, ErrInvalidEntry, tc.name)
		}
	}
}
