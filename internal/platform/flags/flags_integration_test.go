//go:build integration

package flags_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/flags"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// Настоящий flagd: правило по tenantId включает признак одной
// организации и не включает другой.
func TestFlagd_PerTenant(t *testing.T) {
	t.Parallel()
	a, b := uuid.New(), uuid.New()
	srv := testkit.Flagd(t, testkit.TenantFlags(t, flags.CorporateSSO, a))
	f, err := flags.New(t.Context(), srv.Config())
	require.NoError(t, err)

	on, err := f.Enabled(t.Context(), flags.CorporateSSO, a)
	require.NoError(t, err)
	assert.True(t, on)
	on, err = f.Enabled(t.Context(), flags.CorporateSSO, b)
	require.NoError(t, err)
	assert.False(t, on)
	on, err = f.Enabled(t.Context(), "absent", a)
	require.NoError(t, err)
	assert.False(t, on)
}

// Правка файла признаков применяется без перезапуска flagd (как правка
// ConfigMap flagd-flags в кластере, deploy/flagd/README.md).
func TestFlagd_Reload(t *testing.T) {
	t.Parallel()
	a := uuid.New()
	srv := testkit.Flagd(t, testkit.TenantFlags(t, flags.CorporateSSO))
	f, err := flags.New(t.Context(), srv.Config())
	require.NoError(t, err)
	on, err := f.Enabled(t.Context(), flags.CorporateSSO, a)
	require.NoError(t, err)
	require.False(t, on)
	srv.SetFlags(t, testkit.TenantFlags(t, flags.CorporateSSO, a))
	require.Eventually(t, func() bool {
		on, err := f.Enabled(t.Context(), flags.CorporateSSO, a)
		return err == nil && on
	}, 30*time.Second, 200*time.Millisecond, "flagd применил новый файл")
}

// Файл признаков из репозитория (deploy/flagd/flags.json) читается flagd,
// и corporate-sso в нём выключен всем: включение — правкой перечня.
func TestFlagd_DeployFile(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "flagd", "flags.json"))
	require.NoError(t, err)
	srv := testkit.Flagd(t, string(raw))
	f, err := flags.New(t.Context(), srv.Config())
	require.NoError(t, err)
	on, err := f.Enabled(t.Context(), flags.CorporateSSO, uuid.New())
	require.NoError(t, err)
	assert.False(t, on)
}

// Служба недоступна — ошибка оценки (вызывающий отвечает 503).
func TestFlagd_Unavailable(t *testing.T) {
	t.Parallel()
	f, err := flags.New(t.Context(), config.Flags{OFREPURL: "http://127.0.0.1:1", Timeout: time.Second})
	require.NoError(t, err)
	_, err = f.Enabled(t.Context(), flags.CorporateSSO, uuid.New())
	require.Error(t, err)
}
