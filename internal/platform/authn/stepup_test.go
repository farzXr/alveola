package authn

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
)

// Результат задачи: отсутствие и устаревание второго фактора дают
// требование повторной аутентификации (FR-2a, FR-4), а не отказ в
// доступе. Второй фактор подтверждают acr ЛИБО полный набор amr;
// давность проверяется после уровня.
func TestStepUpPolicy_Check(t *testing.T) {
	t.Parallel()
	now := testNow
	fresh := now.Add(-5 * time.Minute)
	stale := now.Add(-16 * time.Minute)
	cases := []struct {
		name string
		p    Principal
		ok   bool
	}{
		{"нет ни acr, ни amr", Principal{AuthTime: fresh}, false},
		{"только пароль: acr 1, amr pwd", Principal{ACR: "1", AMR: []string{"pwd"}, AuthTime: fresh}, false},
		{"amr только otp", Principal{AMR: []string{"otp"}, AuthTime: fresh}, false},
		{"amr pwd и otp, свежая аутентификация", Principal{AMR: []string{"pwd", "otp"}, AuthTime: fresh}, true},
		{"acr mfa, свежая аутентификация", Principal{ACR: ACRMFA, AuthTime: fresh}, true},
		{"acr mfa, аутентификация 16 минут назад", Principal{ACR: ACRMFA, AuthTime: stale}, false},
		{"amr pwd и otp, устаревшая аутентификация", Principal{AMR: []string{"otp", "pwd"}, AuthTime: stale}, false},
		{"acr mfa без auth_time", Principal{ACR: ACRMFA}, false},
		{"ровно 15 минут", Principal{ACR: ACRMFA, AuthTime: now.Add(-15 * time.Minute)}, true},
	}
	for _, tc := range cases {
		err := StaffPolicy.Check(tc.p, now)
		if tc.ok {
			assert.NoError(t, err, tc.name)
			continue
		}
		require.Error(t, err, tc.name)
		assert.True(t, apperr.Is(err, apperr.StepUpRequired), "%s: вид %s", tc.name, apperr.KindOf(err))
		c, ok := ChallengeOf(err)
		require.True(t, ok, tc.name)
		assert.Equal(t, ACRMFA, c.ACRValues)
		assert.Equal(t, 15*time.Minute, c.MaxAge)
	}
}

// Без ограничения давности достаточно уровня.
func TestStepUpPolicy_NoMaxAge(t *testing.T) {
	t.Parallel()
	p := StepUpPolicy{ACR: ACRMFA}
	assert.NoError(t, p.Check(Principal{ACR: ACRMFA}, testNow))
	assert.Error(t, p.Check(Principal{ACR: "1"}, testNow))
}

// Заголовок RFC 9470: клиент узнаёт, с какими параметрами войти снова.
func TestStepUpChallenge_WWWAuthenticate(t *testing.T) {
	t.Parallel()
	err := StaffPolicy.Check(Principal{ACR: "1"}, testNow)
	c, ok := ChallengeOf(err)
	require.True(t, ok)
	assert.Equal(t,
		`Bearer error="insufficient_user_authentication", error_description="A different authentication level is required", acr_values="mfa", max_age=900`,
		c.WWWAuthenticate())
	assert.NotContains(t, c.WWWAuthenticate(), "pwd", "причина отказа клиенту не раскрывается")
}
