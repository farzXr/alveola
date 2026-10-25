package activity

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/admin/domain"
	"alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

var now = time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)

// memRepo — хранилище журнала в памяти с семантикой repo.Activity:
// повтор идентификатора не записывается, страница — новые первыми.
type memRepo struct {
	mu      sync.Mutex
	rows    []domain.Activity
	expires map[uuid.UUID]time.Time
	// retention — последний вызов SetRetention.
	retention map[uuid.UUID]int32
}

func newMemRepo() *memRepo {
	return &memRepo{expires: map[uuid.UUID]time.Time{}, retention: map[uuid.UUID]int32{}}
}

func (m *memRepo) Insert(_ context.Context, a domain.Activity, expiresAt, _ time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.expires[a.ID]; ok {
		return false, nil
	}
	m.rows = append(m.rows, a)
	m.expires[a.ID] = expiresAt
	return true, nil
}

func (m *memRepo) Page(_ context.Context, f Filter) ([]domain.Activity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows := slices.Clone(m.rows)
	slices.SortFunc(rows, func(a, b domain.Activity) int {
		if c := b.OccurredAt.Compare(a.OccurredAt); c != 0 {
			return c
		}
		return slices.Compare(b.ID[:], a.ID[:])
	})
	var out []domain.Activity
	for _, a := range rows {
		after := f.After == nil || a.OccurredAt.Before(f.After.OccurredAt) ||
			(a.OccurredAt.Equal(f.After.OccurredAt) && slices.Compare(a.ID[:], f.After.ID[:]) < 0)
		if a.TenantID != f.TenantID || !after || (len(f.Actions) > 0 && !slices.Contains(f.Actions, string(a.Action))) {
			continue
		}
		if f.ActorUserID != uuid.Nil && (a.ActorType != domain.ActivityActorUser || a.ActorID != f.ActorUserID.String()) {
			continue
		}
		out = append(out, a)
		if len(out) == f.Limit {
			break
		}
	}
	return out, nil
}

func (m *memRepo) SetRetention(_ context.Context, tenantID uuid.UUID, days int32) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retention[tenantID] = days
	return 0, nil
}

func entry(tenantID uuid.UUID, at time.Time) domain.Activity {
	return domain.Activity{TenantID: tenantID, ActorType: domain.ActivityActorUser, ActorID: uuid.NewString(),
		Action: domain.ActivityRuleCreated, TargetType: domain.TargetRule, TargetID: uuid.NewString(), OccurredAt: at}
}

// tenantWith — порт Tenant Management: организация в статусе status с
// заданным сроком истории тарифа.
func tenantWith(t *testing.T, status tenantport.Status, days int32) *tenantmocks.Tenant {
	t.Helper()
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetTenant(mock.Anything, mock.Anything).
		Return(tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{Status: status}}, nil).Maybe()
	tenants.EXPECT().GetPlanLimits(mock.Anything, mock.Anything).
		Return(tenantport.GetPlanLimitsResponse{HistoryRetentionDays: days}, nil).Maybe()
	return tenants
}

// US-705: запись хранится по сроку истории тарифа от момента действия;
// повтор события (тот же event_id) — Duplicate без второй записи.
func TestRecordActivity_RetentionAndDuplicate(t *testing.T) {
	t.Parallel()
	repo := newMemRepo()
	s := New(repo, tenantWith(t, tenantport.StatusActive, 90), clock.NewFake(now), nil)
	tenantID, eventID := uuid.New(), uuid.New()
	req := port.RecordActivityRequest{EventID: eventID, Entry: entry(tenantID, now.Add(-time.Hour))}

	resp, err := s.RecordActivity(t.Context(), req)
	require.NoError(t, err)
	assert.False(t, resp.Duplicate)
	assert.Equal(t, now.Add(-time.Hour).AddDate(0, 0, 90), repo.expires[eventID])
	require.Len(t, repo.rows, 1)
	assert.Equal(t, eventID, repo.rows[0].ID, "идентификатор записи — event_id")

	resp, err = s.RecordActivity(t.Context(), req)
	require.NoError(t, err)
	assert.True(t, resp.Duplicate)
	assert.Len(t, repo.rows, 1)
}

// Сотрудник платформы в журнал организации не входит: такая запись —
// дефект источника (apperr.Invalid), к Tenant Management не обращаемся.
func TestRecordActivity_RejectsPlatformOperator(t *testing.T) {
	t.Parallel()
	repo := newMemRepo()
	s := New(repo, tenantmocks.NewTenant(t), clock.NewFake(now), nil)
	e := entry(uuid.New(), now)
	e.ActorType, e.ActorID = "PLATFORM_OPERATOR", "op-1"
	_, err := s.RecordActivity(t.Context(), port.RecordActivityRequest{EventID: uuid.New(), Entry: e})
	require.ErrorIs(t, err, domain.ErrInvalidActivity)
	assert.True(t, apperr.Is(err, apperr.Invalid))
	assert.Empty(t, repo.rows)
}

// Поздняя доставка после удаления данных организации не возвращает её
// журнал: организации нет либо она ожидает удаления — запись
// отбрасывается без ошибки (иначе потребитель повторял бы доставку).
func TestRecordActivity_DropsDeletedTenant(t *testing.T) {
	t.Parallel()
	repo := newMemRepo()
	gone := tenantmocks.NewTenant(t)
	gone.EXPECT().GetTenant(mock.Anything, mock.Anything).
		Return(tenantport.GetTenantResponse{}, apperr.New(apperr.NotFound, "нет организации"))
	_, err := New(repo, gone, clock.NewFake(now), nil).
		RecordActivity(t.Context(), port.RecordActivityRequest{EventID: uuid.New(), Entry: entry(uuid.New(), now)})
	require.NoError(t, err)

	pending := tenantWith(t, tenantport.StatusPendingDeletion, 90)
	_, err = New(repo, pending, clock.NewFake(now), nil).
		RecordActivity(t.Context(), port.RecordActivityRequest{EventID: uuid.New(), Entry: entry(uuid.New(), now)})
	require.NoError(t, err)
	assert.Empty(t, repo.rows)
}

// Страницы журнала: новые первыми, курсор продолжает с места последней
// записи без пропусков и повторов (в том числе при равных моментах);
// отбор по действию и пользователю; чужая организация не видна.
func TestQueryActivityLog_Pages(t *testing.T) {
	t.Parallel()
	repo := newMemRepo()
	s := New(repo, tenantWith(t, tenantport.StatusActive, 30), clock.NewFake(now), nil)
	tenantID := uuid.New()
	user := uuid.New()
	for i := range 5 {
		e := entry(tenantID, now.Add(-time.Duration(i/2)*time.Minute)) // пары с равным моментом
		if i == 3 {
			e.ActorID, e.Action, e.TargetType = user.String(), domain.ActivityMemberInvited, domain.TargetInvitation
		}
		_, err := s.RecordActivity(t.Context(), port.RecordActivityRequest{EventID: uuid.New(), Entry: e})
		require.NoError(t, err)
	}
	_, err := s.RecordActivity(t.Context(), port.RecordActivityRequest{EventID: uuid.New(), Entry: entry(uuid.New(), now)})
	require.NoError(t, err)

	var got []domain.Activity
	cursor := ""
	for range 3 {
		resp, err := s.QueryActivityLog(t.Context(), port.QueryActivityLogRequest{TenantID: tenantID,
			Page: port.PageRequest{Cursor: cursor, Limit: 2}})
		require.NoError(t, err)
		got = append(got, resp.Entries...)
		cursor = resp.Page.NextCursor
		if cursor == "" {
			break
		}
	}
	require.Len(t, got, 5)
	ids := map[uuid.UUID]bool{}
	for i, e := range got {
		ids[e.ID] = true
		if i > 0 {
			assert.False(t, e.OccurredAt.After(got[i-1].OccurredAt), "новые первыми")
		}
	}
	assert.Len(t, ids, 5, "без повторов")

	resp, err := s.QueryActivityLog(t.Context(), port.QueryActivityLogRequest{TenantID: tenantID,
		Actions: []port.ActivityAction{port.ActivityMemberInvited}})
	require.NoError(t, err)
	require.Len(t, resp.Entries, 1)
	resp, err = s.QueryActivityLog(t.Context(), port.QueryActivityLogRequest{TenantID: tenantID, ActorUserID: user})
	require.NoError(t, err)
	require.Len(t, resp.Entries, 1)
	assert.Equal(t, user.String(), resp.Entries[0].ActorID)
}

// Чужой курсор — 400 (у операции нет 422); неизвестное действие и
// незаданная организация — нарушение входа.
func TestQueryActivityLog_Refusals(t *testing.T) {
	t.Parallel()
	s := New(newMemRepo(), tenantmocks.NewTenant(t), clock.NewFake(now), nil)
	for _, cursor := range []string{"не-base64!", "bm9waXBl", "MTIzfG5vdC1hLXV1aWQ"} {
		_, err := s.QueryActivityLog(t.Context(), port.QueryActivityLogRequest{TenantID: uuid.New(),
			Page: port.PageRequest{Cursor: cursor}})
		assert.True(t, apperr.Is(err, apperr.BadRequest), cursor)
	}
	_, err := s.QueryActivityLog(t.Context(), port.QueryActivityLogRequest{TenantID: uuid.New(),
		Actions: []port.ActivityAction{"RULE_STOLEN"}})
	assert.True(t, apperr.Is(err, apperr.Invalid))
	_, err = s.QueryActivityLog(t.Context(), port.QueryActivityLogRequest{})
	assert.True(t, apperr.Is(err, apperr.Invalid))
}

// Смена тарифа: срок хранения записей организации — срок истории нового
// тарифа; организации нет — нечего пересчитывать.
func TestApplyRetention(t *testing.T) {
	t.Parallel()
	repo := newMemRepo()
	tenantID := uuid.New()
	require.NoError(t, New(repo, tenantWith(t, tenantport.StatusActive, 365), clock.NewFake(now), nil).
		ApplyRetention(t.Context(), tenantID))
	assert.Equal(t, int32(365), repo.retention[tenantID])

	gone := tenantmocks.NewTenant(t)
	gone.EXPECT().GetPlanLimits(mock.Anything, mock.Anything).
		Return(tenantport.GetPlanLimitsResponse{}, apperr.New(apperr.NotFound, "нет организации"))
	other := uuid.New()
	require.NoError(t, New(repo, gone, clock.NewFake(now), nil).ApplyRetention(t.Context(), other))
	assert.NotContains(t, repo.retention, other)
}

func TestExpiresAt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 28, 22, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	assert.Equal(t, at.UTC().Add(7*24*time.Hour), ExpiresAt(at, 7))
	assert.Equal(t, at.UTC(), ExpiresAt(at, -1), "отрицательный срок — немедленное истечение")
}
