package audit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/clock"
)

// memLog — журнал в памяти: Repository и Reader над одним срезом.
type memLog struct {
	mu      sync.Mutex
	entries []Entry
}

func (m *memLog) Append(_ context.Context, e Entry) error {
	if err := e.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, e)
	return nil
}

func (m *memLog) ByCorrelation(_ context.Context, corr uuid.UUID, phase Phase) (Entry, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.entries {
		if e.CorrelationID == corr && e.Phase == phase {
			return e, true, nil
		}
	}
	return Entry{}, false, nil
}

// Query — новые первыми, курсор (occurred_at, audit_id), отбор по
// организации.
func (m *memLog) Query(_ context.Context, f Filter) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := slices.Clone(m.entries)
	slices.SortFunc(all, func(a, b Entry) int {
		if c := b.OccurredAt.Compare(a.OccurredAt); c != 0 {
			return c
		}
		return bytes.Compare(b.AuditID[:], a.AuditID[:])
	})
	var out []Entry
	for _, e := range all {
		if f.TenantID != uuid.Nil && e.TenantID != f.TenantID {
			continue
		}
		if f.After != nil && (e.OccurredAt.After(f.After.OccurredAt) ||
			e.OccurredAt.Equal(f.After.OccurredAt) && bytes.Compare(e.AuditID[:], f.After.AuditID[:]) >= 0) {
			continue
		}
		out = append(out, e)
		if len(out) == f.Limit {
			break
		}
	}
	return out, nil
}

// fakeKeys — шифрование «ключом организации»: открывается только той же
// организацией с теми же связанными данными; ключ организации из
// destroyed уничтожен.
type fakeKeys struct{ destroyed map[uuid.UUID]bool }

var errFakeKey = errors.New("ключ уничтожен")

func (k fakeKeys) Seal(_ context.Context, tenant uuid.UUID, plain, aad []byte) ([]byte, error) {
	return []byte(tenant.String() + "|" + string(aad) + "|" + base64.StdEncoding.EncodeToString(plain)), nil
}

func (k fakeKeys) Open(_ context.Context, tenant uuid.UUID, sealed, aad []byte) ([]byte, error) {
	if k.destroyed[tenant] {
		return nil, errFakeKey
	}
	prefix := tenant.String() + "|" + string(aad) + "|"
	if !strings.HasPrefix(string(sealed), prefix) {
		return nil, errors.New("чужой шифротекст")
	}
	return base64.StdEncoding.DecodeString(strings.TrimPrefix(string(sealed), prefix))
}

type fakeNames map[uuid.UUID]string

func (n fakeNames) TenantName(_ context.Context, id uuid.UUID) (string, error) {
	name, ok := n[id]
	if !ok {
		return "", errors.New("организации нет")
	}
	return name, nil
}

func newWriter(t *testing.T, names fakeNames) (*Writer, *memLog, *clock.Fake) {
	t.Helper()
	log := &memLog{}
	clk := clock.NewFake(time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC))
	return NewWriter(log, log, fakeKeys{}, names, clk), log, clk
}

// open расшифровывает оболочку jsonb-колонки.
func open(t *testing.T, raw json.RawMessage, tenant uuid.UUID, aad string) map[string]any {
	t.Helper()
	var env envelope
	require.NoError(t, json.Unmarshal(raw, &env))
	ct, err := base64.StdEncoding.DecodeString(env.CT)
	require.NoError(t, err)
	plain, err := fakeKeys{}.Open(t.Context(), tenant, ct, []byte(aad))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(plain, &out))
	return out
}

var operator = Actor{Type: ActorPlatformOperator, ID: "op-1"}

// Двухфазная запись (10j/06, twoPhaseRule): начало — до операции,
// завершение — второй записью с тем же correlation_id, организацией,
// субъектом, действием, объектом и снимком названия; состояние до — в
// записи начала, после и введённая причина — шифротекстом ключа
// организации; открытые колонки — без персональных данных.
func TestWriter_BeginComplete(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	w, log, clk := newWriter(t, fakeNames{tenant: "Школа № 42"})
	corr, err := w.Begin(t.Context(), operator, Intent{
		TenantID: tenant, Action: "TENANT_BLOCKED", TargetType: "organization", TargetID: tenant.String(),
		ReasonCode: "TERMS_VIOLATION", BeforeState: json.RawMessage(`{"status":"ACTIVE"}`),
		ReasonDetail: "рассылка спама с устройств, обращение Иванова И. И.",
	})
	require.NoError(t, err)
	clk.Advance(time.Second)
	id, err := w.Complete(t.Context(), corr, Result{Outcome: OutcomeSucceeded, AfterState: json.RawMessage(`{"status":"BLOCKED_ADMIN"}`)})
	require.NoError(t, err)

	require.Len(t, log.entries, 2)
	begin, done := log.entries[0], log.entries[1]
	assert.Equal(t, PhaseBegin, begin.Phase)
	assert.Empty(t, begin.Outcome)
	assert.Equal(t, PhaseComplete, done.Phase)
	assert.Equal(t, id, done.AuditID)
	assert.Equal(t, OutcomeSucceeded, done.Outcome)
	assert.Equal(t, corr, done.CorrelationID)
	assert.Equal(t, corr, begin.CorrelationID)
	for _, f := range []func(Entry) any{
		func(e Entry) any { return e.TenantID }, func(e Entry) any { return e.Actor },
		func(e Entry) any { return e.Action }, func(e Entry) any { return e.TargetID },
		func(e Entry) any { return e.ReasonCode },
	} {
		assert.Equal(t, f(begin), f(done))
	}
	assert.Equal(t, begin.TenantNameCiphertext, done.TenantNameCiphertext, "снимок названия — из начала")
	assert.True(t, done.OccurredAt.After(begin.OccurredAt))

	name, err := fakeKeys{}.Open(t.Context(), tenant, begin.TenantNameCiphertext, []byte(aadTenantName))
	require.NoError(t, err)
	assert.Equal(t, "Школа № 42", string(name))
	assert.Equal(t, "ACTIVE", open(t, begin.BeforeStateCiphertext, tenant, aadBefore+begin.AuditID.String())["status"])
	assert.Equal(t, "рассылка спама с устройств, обращение Иванова И. И.",
		open(t, begin.AfterStateCiphertext, tenant, aadAfter+begin.AuditID.String())["reasonDetail"])
	after := open(t, done.AfterStateCiphertext, tenant, aadAfter+done.AuditID.String())
	assert.Equal(t, map[string]any{"status": "BLOCKED_ADMIN"}, after["state"])

	open := strings.Join([]string{begin.Action, begin.TargetType, begin.TargetID, begin.ReasonCode, begin.Actor.ID}, " ")
	assert.NotContains(t, open, "Иванов", "открытые колонки без свободного текста")
	assert.NotContains(t, string(begin.AfterStateCiphertext), "спам", "уточнение — только шифротекстом")

	again, err := w.Complete(t.Context(), corr, Result{Outcome: OutcomeFailed})
	require.NoError(t, err)
	assert.Equal(t, id, again, "повтор завершения — та же запись")
	assert.Len(t, log.entries, 2)

	_, err = w.Complete(t.Context(), uuid.New(), Result{Outcome: OutcomeSucceeded})
	assert.ErrorIs(t, err, ErrNoBegin)
}

// Однофазная запись чтения и отклонённая попытка; запись уровня
// платформы — без шифротекстов, а уточнение у неё запрещено (шифровать
// нечем); организация, которой нет, — отказ записи.
func TestWriter_RecordAndRejected(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	w, log, _ := newWriter(t, fakeNames{tenant: "Офис"})
	_, err := w.Record(t.Context(), operator, Intent{TenantID: tenant, Action: "CLIENT_DATA_VIEWED",
		TargetType: "organization", TargetID: tenant.String(), ReasonCode: "SUPPORT_REQUEST"}, Result{Outcome: OutcomeSucceeded})
	require.NoError(t, err)
	viewed := log.entries[0]
	assert.Equal(t, PhaseSingle, viewed.Phase)
	assert.Equal(t, uuid.Nil, viewed.CorrelationID)
	assert.NotEmpty(t, viewed.TenantNameCiphertext)
	assert.Nil(t, viewed.AfterStateCiphertext, "нет состояния — NULL")

	_, err = w.Rejected(t.Context(), operator, Intent{Action: "TENANT_BLOCKED", TargetType: "organization",
		TargetID: tenant.String(), ReasonCode: "MFA_REQUIRED"})
	require.NoError(t, err)
	rejected := log.entries[1]
	assert.Equal(t, OutcomeFailed, rejected.Outcome)
	assert.Equal(t, uuid.Nil, rejected.TenantID)
	assert.Nil(t, rejected.TenantNameCiphertext)

	_, err = w.Record(t.Context(), operator, Intent{Action: "CLIENT_DATA_VIEWED", TargetType: "platform", TargetID: "*",
		ReasonCode: "SUPPORT_REQUEST", ReasonDetail: "текст"}, Result{Outcome: OutcomeSucceeded})
	assert.ErrorIs(t, err, ErrPlatformPII)
	_, err = w.Record(t.Context(), operator, Intent{TenantID: uuid.New(), Action: "CLIENT_DATA_VIEWED",
		TargetType: "organization", TargetID: "x", ReasonCode: "SUPPORT_REQUEST"}, Result{Outcome: OutcomeSucceeded})
	assert.Error(t, err, "организации нет — снимок названия невозможен")
	_, err = w.Record(t.Context(), Actor{Type: ActorPlatformOperator}, Intent{TenantID: tenant, Action: "X",
		TargetType: "t", TargetID: "x", ReasonCode: "SUPPORT_REQUEST"}, Result{Outcome: OutcomeSucceeded})
	assert.ErrorIs(t, err, ErrInvalidEntry, "без идентификатора субъекта")
	assert.Len(t, log.entries, 2)
}

// Чтение журнала: новые первыми, страницы по курсору без повторов и
// пропусков (в том числе у записей одного момента), название
// организации расшифровано; у организации с уничтоженным ключом —
// пусто, запись в выдаче остаётся; чужой курсор — ErrBadCursor.
func TestQueryService_PagesAndNames(t *testing.T) {
	t.Parallel()
	a, b := uuid.New(), uuid.New()
	w, log, clk := newWriter(t, fakeNames{a: "Школа", b: "Удалённая организация"})
	for i := range 5 {
		tenant := a
		if i%2 == 1 {
			tenant = b
		}
		_, err := w.Record(t.Context(), operator, Intent{TenantID: tenant, Action: "CLIENT_DATA_VIEWED",
			TargetType: "organization", TargetID: tenant.String(), ReasonCode: "SUPPORT_REQUEST"}, Result{Outcome: OutcomeSucceeded})
		require.NoError(t, err)
		if i != 2 {
			clk.Advance(time.Second)
		}
	}
	q := NewQueryService(log, fakeKeys{destroyed: map[uuid.UUID]bool{b: true}}, nil)
	var seen []uuid.UUID
	cursor := ""
	for range 3 {
		page, next, err := q.Query(t.Context(), Filter{Limit: 2}, cursor)
		require.NoError(t, err)
		for _, v := range page {
			seen = append(seen, v.AuditID)
			if v.TenantID == a {
				assert.Equal(t, "Школа", v.TenantName)
			} else {
				assert.Empty(t, v.TenantName, "ключ уничтожен — названия нет")
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	require.Len(t, seen, 5)
	want := make([]uuid.UUID, 0, 5)
	for i := len(log.entries) - 1; i >= 0; i-- {
		want = append(want, log.entries[i].AuditID)
	}
	assert.ElementsMatch(t, want, seen)
	assert.Equal(t, log.entries[4].AuditID, seen[0], "новые первыми")

	_, _, err := q.Query(t.Context(), Filter{}, "не-курсор")
	assert.ErrorIs(t, err, ErrBadCursor)
}
