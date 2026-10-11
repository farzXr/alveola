package email_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/email"
	"alveola/internal/notification/adapter/email/mocks"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/app/system"
	"alveola/internal/notification/domain"
)

// Адаптер выбирает вид письма по номеру повтора, ставит Message-ID из
// записи журнала и возвращает его квитанцией; отказ транспорта
// передаётся вызывающему как есть.
func TestAdapter_Send(t *testing.T) {
	t.Parallel()
	set, err := email.ParseTemplates()
	require.NoError(t, err)
	cfg := email.Config{From: "noreply@alveola.local", BaseURL: "http://localhost:8000"}
	task := delivery.Task{DeliveryID: uuid.New(), To: "ops@example.com", Alert: domain.AlertRef{
		AlertID: uuid.New(), TenantID: uuid.New(), DeviceID: uuid.New(),
		Kind: domain.AlertKindThresholdBreach, Severity: domain.SeverityWarning,
		Metric: domain.MetricCO2PPM, Value: 1200, Threshold: 1000, TriggeredAt: time.Now(),
	}}
	msgID := email.MessageID(task.DeliveryID, cfg.From)

	var subjects []string
	transport := mocks.NewTransport(t)
	transport.EXPECT().Send(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, m email.Message) (string, error) {
			assert.Equal(t, "ops@example.com", m.To)
			assert.Equal(t, msgID, m.Headers["Message-ID"], "Message-ID выведен из delivery_id")
			assert.Contains(t, m.TextBody, "http://localhost:8000/alerts")
			subjects = append(subjects, m.Subject)
			return m.Headers["Message-ID"], nil
		}).Twice()
	a := email.New(transport, set, cfg)

	r, err := a.Send(t.Context(), task)
	require.NoError(t, err)
	assert.Equal(t, msgID, r.ProviderMessageID)

	task.Alert.RepeatIndex = 1
	_, err = a.Send(t.Context(), task)
	require.NoError(t, err)
	require.Len(t, subjects, 2)
	assert.True(t, strings.HasPrefix(subjects[0], "[Alveola] Предупреждение: CO₂ 1200 ppm"), subjects[0])
	assert.True(t, strings.HasPrefix(subjects[1], "[Alveola] Напоминание (1):"), subjects[1])

	failing := mocks.NewTransport(t)
	failing.EXPECT().Send(mock.Anything, mock.Anything).
		Return("", &delivery.SendError{Reason: "SMTP 451", Err: errors.New("try later")}).Once()
	_, err = email.New(failing, set, cfg).Send(t.Context(), task)
	var se *delivery.SendError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, "SMTP 451", se.Reason)
	assert.False(t, se.Permanent)
}

// Письмо-приглашение (R0.4.7): тема с названием организации, роль
// по-русски, срок в UTC и ссылка на экран приёма приглашения с токеном;
// Message-ID — из записи журнала (delivery_id = request_id).
func TestAdapter_SendSystemInvitation(t *testing.T) {
	t.Parallel()
	set, err := email.ParseTemplates()
	require.NoError(t, err)
	cfg := email.Config{From: "noreply@alveola.local", BaseURL: "https://app.alveola.ru/"}
	opened := "abcDEF_123"
	task := system.Task{DeliveryID: uuid.New(), Notification: domain.SystemNotification{
		RequestID: uuid.New(), TenantID: uuid.New(), Template: domain.TemplateInvitation, Channel: domain.ChannelEmail,
		Address: "guest@example.test", OrganizationName: "Гимназия № 1", Role: "ADMIN",
		ExpiresAt: time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC), Secret: opened,
	}}
	transport := mocks.NewTransport(t)
	transport.EXPECT().Send(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, m email.Message) (string, error) {
			assert.Equal(t, "guest@example.test", m.To)
			assert.Equal(t, "[Alveola] Приглашение в организацию «Гимназия № 1»", m.Subject)
			assert.Contains(t, m.TextBody, "Администратор организации")
			assert.Contains(t, m.TextBody, "10.10.2026 09:00 UTC")
			assert.Contains(t, m.TextBody, "https://app.alveola.ru/invitations/abcDEF_123\n")
			assert.Equal(t, email.MessageID(task.DeliveryID, cfg.From), m.Headers["Message-ID"])
			return "", nil
		}).Once()
	r, err := email.New(transport, set, cfg).SendSystem(t.Context(), task)
	require.NoError(t, err)
	assert.Equal(t, email.MessageID(task.DeliveryID, cfg.From), r.ProviderMessageID)

	task.Notification.Template = "PAYMENT_FAILED"
	_, err = email.New(mocks.NewTransport(t), set, cfg).SendSystem(t.Context(), task)
	var se *delivery.SendError
	require.ErrorAs(t, err, &se)
	assert.True(t, se.Permanent, "шаблона нет — повтор не поможет")
}
