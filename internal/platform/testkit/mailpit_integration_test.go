//go:build integration

package testkit_test

import (
	"net/smtp"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Письмо, принятое по SMTP, находится поиском по адресу получателя.
func TestMailpit_ReceivesAndSearches(t *testing.T) {
	t.Parallel()
	mp := testkit.Mailpit(t)
	to := "probe-" + uuid.NewString()[:8] + "@example.com"
	require.NoError(t, smtp.SendMail(mp.SMTPAddr, nil, "noreply@alveola.local", []string{to},
		[]byte("To: "+to+"\r\nSubject: probe\r\n\r\nhello\r\n")))

	msgs := mp.WaitFor(t, to, 1, 10*time.Second)
	require.Len(t, msgs, 1)
	assert.Equal(t, "probe", msgs[0].Subject)
	require.Len(t, msgs[0].To, 1)
	assert.Equal(t, to, msgs[0].To[0].Address)
	text, err := mp.Text(t.Context(), msgs[0].ID)
	require.NoError(t, err)
	assert.Contains(t, text, "hello")
}
