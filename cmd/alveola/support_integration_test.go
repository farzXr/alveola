//go:build integration

package main

import (
	"io"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/authn"
	"alveola/internal/platform/testkit"
)

func getWith(t *testing.T, url, token string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, string(body)
}

// Слушатели собранного приложения (R0.4.6): операции консоли поддержки —
// только на http.support_addr и только сотруднику с подтверждённым вторым
// фактором; клиентский слушатель их не обслуживает (T-71).
func TestServe_SupportListener(t *testing.T) {
	a := setEnv(t)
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
	staff := func(acr string) string {
		now := time.Now()
		return a.idp.Sign(t, map[string]any{
			"iss": a.idp.Issuer(testkit.OIDCPlatformRealm), "sub": uuid.NewString(), "aud": testkit.OIDCPlatformID,
			"exp": now.Add(5 * time.Minute).Unix(), "auth_time": now.Unix(), "acr": acr,
			"realm_access": map[string]any{"roles": []string{authn.PlatformSupport}},
		})
	}
	support := "http://" + a.support + "/api/v1/support/organizations"

	status, h, _ := getWith(t, support, "")
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "Bearer", h.Get("WWW-Authenticate"))
	status, _, _ = getWith(t, support, a.idp.Token(t, uuid.New(), uuid.New()))
	assert.Equal(t, http.StatusUnauthorized, status, "токен области клиентов консоли не годится")

	status, h, body := getWith(t, support, staff("1"))
	assert.Equal(t, http.StatusUnauthorized, status, body)
	assert.Contains(t, h.Get("WWW-Authenticate"), `acr_values="mfa", max_age=900`, "требование подтверждения, а не отказ")

	status, _, body = getWith(t, support, staff("mfa"))
	assert.Equal(t, http.StatusNotFound, status, "проверки пройдены; операции консоли — с R1.4")
	assert.Contains(t, body, "problems/not-found")

	status, _, _ = getWith(t, "http://"+a.public+"/api/v1/support/organizations", staff("mfa"))
	assert.Equal(t, http.StatusNotFound, status, "клиентский слушатель консоль не обслуживает")
	status, _, _ = getWith(t, "http://"+a.support+"/api/v1/me", a.idp.Token(t, uuid.New(), uuid.New()))
	assert.Equal(t, http.StatusNotFound, status, "слушатель консоли не обслуживает клиентский API")
}
