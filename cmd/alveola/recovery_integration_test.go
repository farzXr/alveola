//go:build integration

package main

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// passwordReset — POST /auth/password-reset от анонимного клиента: без
// сессии, без CSRF (security: [] контракта).
func passwordReset(t *testing.T, base, email string) (testkit.Page, time.Duration) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/api/v1/auth/password-reset",
		strings.NewReader(`{"email":"`+email+`"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	p := testkit.NewBrowser(t).Do(t, req)
	return p, time.Since(start)
}

var updatePasswordForm = regexp.MustCompile(`<form[^>]*id="kc-passwd-update-form"[^>]*action="([^"]+)"`)

// US-104: ответ на запрос восстановления не зависит от существования
// учётной записи — тот же код, те же заголовки и тело, сопоставимое время;
// при наличии учётной записи приходит письмо со ссылкой. Новый пароль
// пользователь вводит на странице Keycloak (пароль через платформу не
// проходит, NFR-SEC-4) и входит с ним через BFF; старый больше не годится.
func TestServe_US104_PasswordReset(t *testing.T) {
	a, kc := setEnvKeycloak(t)
	base := "http://" + a.public
	done := startRun(t, a)
	defer func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	}()
	email := "forgot-" + uuid.NewString()[:8] + "@example.test"
	const (
		oldPassword = "Забытый-пароль-123" //nolint:gosec // пароли учётной записи тестового Keycloak
		newPassword = "Новый-пароль-4567"  //nolint:gosec // то же
	)
	kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{Email: email, Password: oldPassword, EmailVerified: true})
	absent := "absent-" + uuid.NewString()[:8] + "@example.test"

	// Прогрев: первый запрос к приложению платит за установку соединений.
	passwordReset(t, base, "warmup-"+uuid.NewString()[:8]+"@example.test")
	known, knownTook := passwordReset(t, base, email)
	unknown, unknownTook := passwordReset(t, base, absent)
	assert.Equal(t, http.StatusAccepted, known.StatusCode, known.Body)
	assert.Equal(t, known.StatusCode, unknown.StatusCode)
	assert.Equal(t, known.Body, unknown.Body)
	for _, h := range []string{"Content-Type", "Content-Length", "Cache-Control"} {
		assert.Equal(t, known.Header.Get(h), unknown.Header.Get(h), h)
	}
	// Время: обращение к Keycloak вынесено из запроса, поэтому оба ответа
	// — доли миллисекунды обработки; разница в сотни миллисекунд (поиск и
	// отправка письма) выдала бы существование адреса.
	assert.Less(t, knownTook, 250*time.Millisecond)
	assert.Less(t, unknownTook, 250*time.Millisecond)
	assert.InDelta(t, knownTook.Seconds(), unknownTook.Seconds(), 0.1)

	// Письмо — только существующей учётной записи.
	msgs := kc.Mailpit.WaitFor(t, email, 1, 30*time.Second)
	assert.Contains(t, msgs[0].Subject, "Обновление")
	time.Sleep(2 * time.Second)
	none, err := kc.Mailpit.Search(t.Context(), "to:"+absent)
	require.NoError(t, err)
	assert.Empty(t, none, "письма на несуществующий адрес нет")

	// Ссылка из письма: страница Keycloak со сменой пароля.
	text, err := kc.Mailpit.Text(t.Context(), msgs[0].ID)
	require.NoError(t, err)
	link := actionLink.FindString(text)
	require.NotEmpty(t, link)
	b := testkit.NewBrowser(t)
	page := b.Get(t, link)
	if confirm := regexp.MustCompile(`href="([^"]*action-token[^"]*)"`).FindStringSubmatch(page.Body); confirm != nil {
		page = b.Get(t, html.UnescapeString(confirm[1]))
	}
	for page.StatusCode == http.StatusFound && strings.HasPrefix(page.Location(), kc.BaseURL) {
		page = b.Get(t, page.Location())
	}
	form := updatePasswordForm.FindStringSubmatch(page.Body)
	require.NotNil(t, form, "форма смены пароля Keycloak")
	page = b.PostForm(t, page.Resolve(html.UnescapeString(form[1])), url.Values{
		"password-new": {newPassword}, "password-confirm": {newPassword},
	})
	require.Contains(t, []int{http.StatusFound, http.StatusOK}, page.StatusCode, page.Body)

	// Вход через BFF с новым паролем — успешен.
	login := testkit.NewBrowser(t)
	start := login.Get(t, base+"/api/v1/auth/login")
	back := login.Login(t, kc, start, testkit.Credentials{Email: email, Password: newPassword})
	cb := login.Get(t, back.Location())
	require.Equal(t, http.StatusFound, cb.StatusCode, cb.Body)
	assert.Equal(t, email, me(t, login, base)["email"])

	// Старый пароль не принимается: форма входа возвращается с отказом.
	stale := testkit.NewBrowser(t)
	p := stale.Get(t, base+"/api/v1/auth/login")
	for p.StatusCode == http.StatusFound && strings.HasPrefix(p.Location(), kc.BaseURL) {
		p = stale.Get(t, p.Location())
	}
	action := regexp.MustCompile(`<form[^>]*action="([^"]+)"`).FindStringSubmatch(p.Body)
	require.NotNil(t, action)
	p = stale.PostForm(t, p.Resolve(html.UnescapeString(action[1])), url.Values{"username": {email}, "password": {oldPassword}})
	assert.Equal(t, http.StatusOK, p.StatusCode, "старый пароль — снова форма входа, а не возврат с кодом")
	assert.Contains(t, p.Body, `name="password"`)
}
