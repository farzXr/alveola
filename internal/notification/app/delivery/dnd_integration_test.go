//go:build integration

package delivery_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/app/preferences"
	"alveola/internal/notification/app/recipients"
	"alveola/internal/notification/domain"
	"alveola/internal/notification/domain/prefs"
	"alveola/internal/platform/clock"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// withPreferences — доставка env с отбором адресатов по предпочтениям
// (R1.6.4) и часами clk.
func (e *env) withPreferences(t *testing.T, clk clock.Clock) {
	t.Helper()
	members := tenantmocks.NewTenant(t)
	members.EXPECT().ListMembers(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, _ tenantport.ListMembersRequest) (tenantport.ListMembersResponse, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			return tenantport.ListMembersResponse{Members: append([]tenantport.MembershipInfo(nil), e.members...)}, nil
		}).Maybe()
	sel, err := recipients.New(recipients.Deps{Members: members, Channels: e.ch,
		Preferences: preferences.New(e.pool, repo.NewPreferences(), repo.NewChannels(), clk), Clock: clk,
		Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	e.svc = delivery.New(delivery.Deps{Pool: e.pool, Deliveries: repo.New(), Queue: e.q, Recipients: sel,
		Addresses: e.ch, Senders: map[domain.Channel]delivery.Sender{domain.ChannelEmail: e.mail}, Clock: clk,
		Logger: slog.New(slog.DiscardHandler)})
}

// prefer записывает предпочтения пользователя напрямую (в обход проверки
// контактов: подписку могли отозвать после настройки).
func (e *env) prefer(t *testing.T, user uuid.UUID, p prefs.Preferences) {
	t.Helper()
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
		return repo.NewPreferences().Upsert(t.Context(), tx, user, p, time.Now())
	}))
}

// US-604, FR-30, FR-30a; TC-FR30a-01: «Given задано окно „Не
// беспокоить“ 22:00–07:00 с часовым поясом Europe/Moscow, When приходит
// тревога severity=warning в 02:00 МСК, Then доставка подавлена с
// отметкой в журнале; When приходит тревога severity=critical, Then она
// доставляется несмотря на окно». Сейчас 23:00 UTC — 02:00 МСК. Предупреждение в окне не отправляется, но
// записывается в журнал SUPPRESSED с причиной DND_WINDOW (без задания);
// критическое в окне доставляется — выбранным для него каналом (почтой).
// Критическое, у выбранного канала которого (push) нет подписки, уходит
// гарантированным каналом — адресом учётной записи. Днём то же
// предупреждение доставляется. Пользователь с выключенными каналами
// некритическое не получает вовсе (без записи), критическое — почтой.
func TestDispatch_US604_DoNotDisturb(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clk := clock.NewFake(time.Date(2026, 10, 11, 23, 0, 0, 0, time.UTC))
	e.withPreferences(t, clk)
	night, err := prefs.NewDNDWindow("22:00", "07:00", "Europe/Moscow")
	require.NoError(t, err)
	owner := e.member("owner@example.test", tenantport.MemberStatusActive)
	e.prefer(t, owner, prefs.Preferences{EnabledChannels: []domain.Channel{domain.ChannelEmail}, DND: &night,
		CriticalChannelDuringDND: domain.ChannelEmail})
	pusher := e.member("pusher@example.test", tenantport.MemberStatusActive)
	e.prefer(t, pusher, prefs.Preferences{EnabledChannels: []domain.Channel{domain.ChannelEmail}, DND: &night,
		CriticalChannelDuringDND: domain.ChannelPush})
	silent := e.member("silent@example.test", tenantport.MemberStatusActive)
	e.prefer(t, silent, prefs.Preferences{EnabledChannels: []domain.Channel{}, CriticalChannelDuringDND: domain.ChannelEmail})

	warning := e.alert()
	require.NoError(t, e.svc.DispatchAlert(t.Context(), warning))
	rows := e.rows(t, warning.AlertID)
	assert.Equal(t, "SUPPRESSED", rows[owner].status)
	assert.Equal(t, "DND_WINDOW", rows[owner].reason)
	assert.True(t, rows[owner].hasChannelRef, "запись — по каналу, который был бы использован")
	assert.Equal(t, "DND_WINDOW", rows[pusher].reason)
	assert.NotContains(t, rows, silent, "каналы выключены — некритическое без записи")
	assert.Empty(t, e.q.args, "подавленное в очередь не ставится")

	critical := e.alert()
	critical.Severity = domain.SeverityCritical
	require.NoError(t, e.svc.DispatchAlert(t.Context(), critical))
	rows = e.rows(t, critical.AlertID)
	for _, u := range []uuid.UUID{owner, pusher, silent} {
		assert.Equal(t, "QUEUED", rows[u].status, "TC-FR30a-01: критическое в окне доставляется")
		assert.Equal(t, "", rows[u].reason)
	}
	assert.Equal(t, "o***@example.test", rows[owner].masked)
	assert.Equal(t, "p***@example.test", rows[pusher].masked, "push без подписки — гарантированный канал")
	assert.Len(t, e.q.args, 3)

	clk.Advance(9 * time.Hour) // 11:00 МСК — вне окна
	day := e.alert()
	require.NoError(t, e.svc.DispatchAlert(t.Context(), day))
	rows = e.rows(t, day.AlertID)
	assert.Equal(t, "QUEUED", rows[owner].status, "вне окна — доставляется")
	assert.NotContains(t, rows, silent)
}
