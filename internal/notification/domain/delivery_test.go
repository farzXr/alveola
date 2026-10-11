package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestMaskEmail(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"alerts@example.com":   "a***@example.com",
		"Ольга@школа.рф":       "О***@школа.рф",
		"x@alveola.local":      "x***@alveola.local",
		"без-собаки":           "***",
		"@example.com":         "***",
		"a.b+tag@sub.example.": "a***@sub.example.",
	}
	for in, want := range cases {
		assert.Equal(t, want, MaskEmail(in), in)
	}
}

// Ключ идемпотентности — пара (тревога, номер повтора): напоминание той
// же тревоги — другой ключ (FR-29), повтор того же события — тот же.
func TestAlertRef_Key(t *testing.T) {
	t.Parallel()
	alert := uuid.New()
	first := AlertRef{AlertID: alert, RepeatIndex: 0}
	again := AlertRef{AlertID: alert, RepeatIndex: 0, Value: 1300}
	reminder := AlertRef{AlertID: alert, RepeatIndex: 1}
	assert.Equal(t, first.Key(), again.Key())
	assert.NotEqual(t, first.Key(), reminder.Key())
}

func TestDelivery_Lifecycle(t *testing.T) {
	t.Parallel()
	ref := AlertRef{AlertID: uuid.New(), TenantID: uuid.New(), DeviceID: uuid.New(), RepeatIndex: 2}
	user := uuid.New()
	ch := ContactChannel{ID: uuid.New(), Channel: ChannelEmail, MaskedAddress: "a***@example.com"}
	d := NewAlertDelivery(uuid.New(), ref, user, ch)
	assert.Equal(t, StatusQueued, d.Status)
	assert.False(t, d.Status.Final())
	assert.Equal(t, ref.TenantID, d.TenantID)
	assert.Equal(t, int32(2), d.RepeatIndex)
	assert.Equal(t, user, d.UserID, "адресат — пользователь (R0.8.3)")
	assert.Equal(t, ch.ID, d.ChannelID)
	assert.Equal(t, "a***@example.com", d.AddressMasked, "маска — из канала")

	d.AttemptFailed("SMTP 451", false)
	assert.Equal(t, StatusQueued, d.Status, "транзиентный отказ: попытка повторится")
	assert.Equal(t, int32(1), d.Attempt)

	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	d.Sent(at, "<id@alveola.local>")
	assert.Equal(t, StatusSent, d.Status)
	assert.True(t, d.Status.Final())
	assert.Equal(t, int32(2), d.Attempt)
	assert.Equal(t, at, d.SentAt)
	assert.Empty(t, d.FailureReason, "отказ прежней попытки снят")

	f := NewAlertDelivery(uuid.New(), ref, user, ch)
	f.AttemptFailed("SMTP 550", true)
	assert.Equal(t, StatusFailed, f.Status)
	assert.True(t, f.Status.Final(), "окончательный отказ не повторяется")

	s := NewAlertDelivery(uuid.New(), ref, user, ch)
	s.Suppress(SuppressedChannelRevoked)
	assert.Equal(t, StatusSuppressed, s.Status)
	assert.Equal(t, SuppressedChannelRevoked, s.SuppressionReason)
	assert.True(t, s.Status.Final(), "подавленное не отправляется")
}
