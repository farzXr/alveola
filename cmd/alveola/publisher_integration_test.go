//go:build integration

package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/testkit"
)

// startPublisher запускает alveola outbox-publisher kind со своим
// служебным слушателем и ждёт его готовности. Конфигурацию процесс читает
// при старте — до неё переменная служебного адреса уже задана.
func startPublisher(t *testing.T, kind string) string {
	t.Helper()
	ops := freeAddr(t)
	t.Setenv("ALVEOLA_HTTP__OPS_ADDR", ops)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"outbox-publisher", kind}, io.Discard) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("публикатор не остановился")
		}
	})
	require.Eventually(t, func() bool {
		code, err := get(t.Context(), "http://"+ops+"/readyz")
		return err == nil && code == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond, "публикатор %s не стал готовым", kind)
	return ops
}

// Результат R1.3.2: отношения синхронизируются из outbox. Регистрация
// организации через клиентский API (serve) и служебная регистрация
// устройства записывают отношения в tenants.outbox и devices.outbox, а
// публикаторы tenant и device — отдельные процессы — переносят их в
// Permify: владелец получает права на организацию и её устройство. Шина
// процесса serve записи RELATION не трогает (их публикует только
// публикатор отношений).
func TestRun_OutboxPublishersSyncRelations(t *testing.T) {
	a, base := startApp(t)
	p := testkit.Permify(t)
	t.Setenv("ALVEOLA_PERMIFY__URL", p.URL)
	t.Setenv("ALVEOLA_PERMIFY__TOKEN", p.Token)
	t.Setenv("ALVEOLA_PERMIFY__TENANT", p.Tenant)
	tenantOps := startPublisher(t, "tenant")
	startPublisher(t, "device")

	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	// Адрес владельца подтверждён (email_verified токена): организация
	// принимает устройства.
	status, body := bearer(t, http.MethodGet, base+"/api/v1/me", token, "")
	require.Equal(t, http.StatusOK, status, body)
	deviceID := registerDevice(t, orgID, "SN-R132-"+uuid.NewString()[:8])

	c := p.Client(t)
	subject := permify.Subject{Type: permify.TypeUser, ID: owner.String()}
	require.Eventually(t, func() bool {
		billing, err1 := c.Check(t.Context(), permify.Entity{Type: permify.TypeOrganization, ID: orgID}, "manage_billing", subject)
		manage, err2 := c.Check(t.Context(), permify.Entity{Type: permify.TypeDevice, ID: deviceID}, "manage", subject)
		return err1 == nil && err2 == nil && billing && manage
	}, 15*time.Second, 100*time.Millisecond, "отношения владельца и устройства не дошли до Permify")

	stranger := permify.Subject{Type: permify.TypeUser, ID: uuid.NewString()}
	ok, err := c.Check(t.Context(), permify.Entity{Type: permify.TypeDevice, ID: deviceID}, "view", stranger)
	require.NoError(t, err)
	assert.False(t, ok, "чужой пользователь прав не получил")

	// Метрики публикатора — на его служебном слушателе.
	resp, err := http.Get("http://" + tenantOps + "/metrics") //nolint:noctx // тест: короткий запрос к локальному слушателю
	require.NoError(t, err)
	metrics, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Contains(t, string(metrics), "alveola_authz_relations_applied_total")
	assert.True(t, strings.Contains(string(metrics), `kind="RELATION"`), "задержка публикации отношений — с меткой kind")
}
