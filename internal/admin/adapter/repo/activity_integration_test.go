//go:build integration

package repo

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/admin/app/activity"
	"alveola/internal/admin/domain"
)

var activityAt = time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)

func act(tenant uuid.UUID, action domain.ActivityAction, at time.Time) domain.Activity {
	return domain.Activity{ID: uuid.New(), TenantID: tenant, ActorType: domain.ActivityActorUser,
		ActorID: uuid.NewString(), Action: action, TargetType: domain.TargetRule, TargetID: uuid.NewString(),
		OccurredAt: at}
}

// Запись по event_id идемпотентна; необязательные поля (объект без
// идентификатора, площадка, основание) хранятся как NULL и читаются
// обратно пустыми; запись автоматики — с именем процесса.
func TestActivity_InsertRoundTrip(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	repo := NewActivity(f.pool)
	tenant := uuid.New()
	user := act(tenant, domain.ActivitySiteRoleGranted, activityAt)
	user.TargetType, user.SiteID = domain.TargetMember, uuid.New()
	system := domain.Activity{ID: uuid.New(), TenantID: tenant, ActorType: domain.ActivityActorSystem,
		ActorID: "monitoring", Action: domain.ActivityAlertResolved, TargetType: domain.TargetAlert,
		ReasonCode: "RULE_DELETED", OccurredAt: activityAt.Add(time.Minute)}

	for _, a := range []domain.Activity{user, system} {
		ok, err := repo.Insert(t.Context(), a, a.OccurredAt.AddDate(0, 0, 30), activityAt)
		require.NoError(t, err)
		assert.True(t, ok)
	}
	again := user
	again.Action = domain.ActivityRuleDeleted
	ok, err := repo.Insert(t.Context(), again, activityAt, activityAt)
	require.NoError(t, err)
	assert.False(t, ok, "повтор события — без второй записи и без изменения первой")

	got, err := repo.Page(t.Context(), activity.Filter{TenantID: tenant, Limit: 10})
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, system, got[0], "новые первыми; пустой объект — пустая строка")
	assert.Equal(t, user, got[1])

	conn := connect(t, f.db.AdminDSN)
	var nullTarget, nullSite bool
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT target_id IS NULL, site_id IS NULL FROM audit.activity_log
		WHERE activity_id = $1`, system.ID).Scan(&nullTarget, &nullSite))
	assert.True(t, nullTarget)
	assert.True(t, nullSite)
}

// Отбор журнала: действие, пользователь-субъект, интервал [from, to),
// продолжение после позиции (occurred_at, activity_id) — в том числе при
// равных моментах; записи другой организации не видны ни отбором, ни
// политикой RLS.
func TestActivity_PageFilters(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	repo := NewActivity(f.pool)
	tenant, other := uuid.New(), uuid.New()
	invited := act(tenant, domain.ActivityMemberInvited, activityAt)
	created := act(tenant, domain.ActivityRuleCreated, activityAt) // тот же момент
	deleted := act(tenant, domain.ActivityRuleDeleted, activityAt.Add(time.Hour))
	foreign := act(other, domain.ActivityRuleCreated, activityAt)
	for _, a := range []domain.Activity{invited, created, deleted, foreign} {
		_, err := repo.Insert(t.Context(), a, a.OccurredAt.AddDate(0, 0, 30), activityAt)
		require.NoError(t, err)
	}
	ids := func(rows []domain.Activity) []uuid.UUID {
		out := make([]uuid.UUID, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	page := func(fl activity.Filter) []uuid.UUID {
		t.Helper()
		fl.TenantID = tenant
		if fl.Limit == 0 {
			fl.Limit = 10
		}
		rows, err := repo.Page(t.Context(), fl)
		require.NoError(t, err)
		return ids(rows)
	}

	all := page(activity.Filter{})
	require.Len(t, all, 3)
	assert.Equal(t, deleted.ID, all[0])
	assert.Equal(t, []uuid.UUID{created.ID}, page(activity.Filter{Actions: []string{"RULE_CREATED"}}))
	assert.ElementsMatch(t, []uuid.UUID{created.ID, deleted.ID},
		page(activity.Filter{Actions: []string{"RULE_CREATED", "RULE_DELETED"}}))
	assert.Equal(t, []uuid.UUID{invited.ID}, page(activity.Filter{ActorUserID: uuid.MustParse(invited.ActorID)}))
	assert.ElementsMatch(t, []uuid.UUID{invited.ID, created.ID},
		page(activity.Filter{From: activityAt, To: activityAt.Add(time.Hour)}), "to — не включительно")

	first := page(activity.Filter{Limit: 2})
	require.Len(t, first, 2)
	rows, err := repo.Page(t.Context(), activity.Filter{TenantID: tenant, Limit: 2})
	require.NoError(t, err)
	last := rows[1]
	rest := page(activity.Filter{After: &activity.Position{OccurredAt: last.OccurredAt, ID: last.ID}})
	require.Len(t, rest, 1, "продолжение при равных моментах — без пропуска")
	assert.Equal(t, all[2], rest[0])

	// RLS: в контексте организации чужие строки не видны и без предиката.
	var n int
	require.NoError(t, f.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM audit.activity_log`).Scan(&n)
	}))
	assert.Equal(t, 3, n)
}

// Смена тарифа: срок хранения всех записей организации — момент действия
// плюс новый срок; повтор ничего не меняет; другая организация не
// затронута. Рабочая роль не удаляет записи журнала (очистка — роль И-15).
func TestActivity_SetRetentionAndNoDelete(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	repo := NewActivity(f.pool)
	tenant, other := uuid.New(), uuid.New()
	mine, foreign := act(tenant, domain.ActivityRuleCreated, activityAt), act(other, domain.ActivityRuleCreated, activityAt)
	for _, a := range []domain.Activity{mine, foreign} {
		_, err := repo.Insert(t.Context(), a, a.OccurredAt.AddDate(0, 0, 30), activityAt)
		require.NoError(t, err)
	}
	n, err := repo.SetRetention(t.Context(), tenant, 365)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	n, err = repo.SetRetention(t.Context(), tenant, 365)
	require.NoError(t, err)
	assert.Zero(t, n, "идемпотентно")

	conn := connect(t, f.db.AdminDSN)
	expires := func(id uuid.UUID) time.Time {
		var at time.Time
		require.NoError(t, conn.QueryRow(t.Context(), `SELECT expires_at FROM audit.activity_log WHERE activity_id = $1`,
			id).Scan(&at))
		return at.UTC()
	}
	assert.Equal(t, activityAt.AddDate(0, 0, 365), expires(mine.ID))
	assert.Equal(t, activityAt.AddDate(0, 0, 30), expires(foreign.ID))

	err = f.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `DELETE FROM audit.activity_log WHERE activity_id = $1`, mine.ID)
		return err
	})
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr), "%v", err)
	assert.Equal(t, "42501", pgErr.Code)
}
