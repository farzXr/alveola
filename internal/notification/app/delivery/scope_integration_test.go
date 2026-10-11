//go:build integration

package delivery_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	tenantport "alveola/internal/tenant/port"
)

// access — решения о доступе получателей в момент отправки: lost —
// пользователи, потерявшие доступ; err — отказ движка.
type access struct {
	lost map[uuid.UUID]bool
	err  error
}

func (a access) Check(_ context.Context, s authz.Subject, p authz.Permission, r authz.Resource) (bool, error) {
	if p != authz.PermView || r.Type != authz.ResourceDevice {
		return false, errors.New("ожидалась проверка device.view")
	}
	return !a.lost[s.UserID], a.err
}

// FR-58 (R1.3.9; сверка R0.10.6, G7-14): получатель, потерявший доступ к
// устройству тревоги между отбором и отправкой (роль на площадке
// отозвана, устройство перенесено), сообщения не получает — запись
// SUPPRESSED с причиной OUT_OF_SCOPE; отказ движка в момент отправки
// доставку не останавливает.
func TestDeliver_OutOfScopeSuppressed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	stays := e.member("stays@example.test", tenantport.MemberStatusActive)
	lost := e.member("lost@example.test", tenantport.MemberStatusActive)
	a := e.alert()
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	require.Len(t, e.q.args, 2)

	svc := delivery.New(delivery.Deps{Pool: e.pool, Deliveries: repo.New(), Queue: e.q,
		Recipients: selector(t, nil, e.ch), Addresses: e.ch,
		Senders: map[domain.Channel]delivery.Sender{domain.ChannelEmail: e.mail},
		Access:  access{lost: map[uuid.UUID]bool{lost: true}}, Clock: clock.System{}, Logger: slog.New(slog.DiscardHandler)})
	for _, args := range e.q.args {
		_, err := svc.Deliver(t.Context(), args, 1, 4)
		require.NoError(t, err)
	}
	got := e.rows(t, a.AlertID)
	assert.Equal(t, "SENT", got[stays].status)
	assert.Equal(t, "SUPPRESSED", got[lost].status)
	assert.Equal(t, "OUT_OF_SCOPE", got[lost].reason)
	assert.Equal(t, []string{"stays@example.test"}, e.mail.to)

	// Движок недоступен в момент отправки — оповещение уходит.
	b := e.alert()
	require.NoError(t, e.svc.DispatchAlert(t.Context(), b))
	down := delivery.New(delivery.Deps{Pool: e.pool, Deliveries: repo.New(), Queue: e.q,
		Recipients: selector(t, nil, e.ch), Addresses: e.ch,
		Senders: map[domain.Channel]delivery.Sender{domain.ChannelEmail: e.mail},
		Access:  access{err: apperr.Wrap(apperr.Unavailable, errors.New("permify недоступен"))}, Clock: clock.System{},
		Logger: slog.New(slog.DiscardHandler)})
	for _, args := range e.q.args[2:] {
		_, err := down.Deliver(t.Context(), args, 1, 4)
		require.NoError(t, err)
	}
	for _, r := range e.rows(t, b.AlertID) {
		assert.Equal(t, "SENT", r.status)
	}
}
