package recovery_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/identity/app/recovery"
	"alveola/internal/identity/app/recovery/mocks"
	"alveola/internal/identity/domain"
	"alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
)

const login = "http://localhost:5173/api/v1/auth/login"

// Запрос только ставится в очередь: провайдер не вызывается до Run,
// ответ одинаков для любого корректного адреса (FR-6).
func TestRequestPasswordReset_QueuesOnly(t *testing.T) {
	t.Parallel()
	p := mocks.NewProvisioner(t)
	svc := recovery.New(p, "alveola-bff", login, slog.New(slog.DiscardHandler))
	for _, email := range []string{"known@example.test", "unknown@example.test"} {
		resp, err := svc.RequestPasswordReset(t.Context(), port.RequestPasswordResetRequest{Email: email})
		require.NoError(t, err)
		assert.Equal(t, port.RequestPasswordResetResponse{}, resp)
	}
	_, err := svc.RequestPasswordReset(t.Context(), port.RequestPasswordResetRequest{Email: "не адрес"})
	require.True(t, apperr.Is(err, apperr.Invalid))
	assert.Equal(t, "/email", apperr.ViolationsOf(err)[0].Pointer)
}

// Обработка: письмо — только существующей включённой учётной записи;
// отсутствующая, отключённая и отказ провайдера письма не дают, а цикл
// продолжает работу.
func TestRun_SendsOnlyToExistingEnabledAccount(t *testing.T) {
	t.Parallel()
	p := mocks.NewProvisioner(t)
	svc := recovery.New(p, "alveola-bff", login, slog.New(slog.DiscardHandler))
	sent := make(chan string, 1)
	p.EXPECT().FindByEmail(mock.Anything, "broken@example.test").Return(domain.Account{}, errors.New("keycloak 503")).Once()
	p.EXPECT().FindByEmail(mock.Anything, "unknown@example.test").Return(domain.Account{}, domain.ErrAccountNotFound).Once()
	p.EXPECT().FindByEmail(mock.Anything, "disabled@example.test").Return(domain.Account{ID: "d", Enabled: false}, nil).Once()
	p.EXPECT().FindByEmail(mock.Anything, "known@example.test").Return(domain.Account{ID: "k", Enabled: true}, nil).Once()
	p.EXPECT().ExecuteActionsEmail(mock.Anything, "k", []string{"UPDATE_PASSWORD"}, 30*time.Minute, "alveola-bff", login).
		RunAndReturn(func(context.Context, string, []string, time.Duration, string, string) error {
			sent <- "k"
			return nil
		}).Once()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()
	for _, email := range []string{"broken@example.test", "unknown@example.test", "Disabled@Example.Test", "known@example.test"} {
		_, err := svc.RequestPasswordReset(t.Context(), port.RequestPasswordResetRequest{Email: email})
		require.NoError(t, err)
	}
	select {
	case id := <-sent:
		assert.Equal(t, "k", id)
	case <-time.After(5 * time.Second):
		t.Fatal("письмо существующей учётной записи не запрошено")
	}
	cancel()
	require.NoError(t, <-done)
}

// Переполненная очередь — запрос отброшен, ответ клиенту тот же.
func TestRequestPasswordReset_QueueFull(t *testing.T) {
	t.Parallel()
	svc := recovery.New(mocks.NewProvisioner(t), "alveola-bff", login, slog.New(slog.DiscardHandler))
	for range 300 {
		_, err := svc.RequestPasswordReset(t.Context(), port.RequestPasswordResetRequest{Email: "a@example.test"})
		require.NoError(t, err)
	}
}
