//go:build isolation

package isolation

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// siteMarker — признак шага 10 в выводе (mutate-isolation.sh).
const siteMarker = "ИЗОЛЯЦИЯ ПЛОЩАДОК НАРУШЕНА"

// itemIDs — значения поля field элементов items ответа перечня.
func itemIDs(t *testing.T, body []byte, field string) []string {
	t.Helper()
	var list struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal(body, &list), string(body))
	out := []string{}
	for _, it := range list.Items {
		v, _ := it[field].(string) //nolint:errcheck // отсутствие поля уронит сравнение
		out = append(out, v)
	}
	return out
}

// Шаг 10 (10-test-strategy.md, раздел 5; FR-10a, FR-51, FR-56; R1.3.10):
// изоляция площадок внутри одной организации. В tenant-A — площадки
// site-A1 и site-A2 и пользователь с ролью только на site-A1. Он пытается
// прочитать устройство site-A2, получить его историю и перечень его команд
// (R1.2.3: перечень одного устройства ограничен проверкой права на само
// устройство, а не областью перечней организации), подтвердить его
// тревогу, изменить его правило и прочитать нераспределённое устройство:
// каждая попытка — 404, неотличимый от ответа для несуществующего
// идентификатора (пункт 4 применяется целиком: тело, заголовки, длина).
// Контроль — те же операции над ресурсами site-A1 ему доступны, а
// перечни устройств, тревог и правил содержат только site-A1.
func TestStep10_SiteIsolationWithinTenant(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	a := s.tenants.A
	sites := testkit.SiteLayer(t, s.db, a)
	as := func(method, path, body string) response {
		return s.as(t, sites.SiteUser, a.ID, method, s.orgA()+path, body)
	}
	to := time.Now().UTC().Truncate(time.Second)
	q := url.Values{"from": {to.Add(-6 * time.Hour).Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)},
		"resolution": {"hour"}}
	missing := uuid.NewString()
	probes := []struct {
		what, method, path, body string
		foreign                  string
	}{
		{"устройство site-A2", http.MethodGet, "/devices/{id}", "", sites.DeviceA2.String()},
		{"история устройства site-A2", http.MethodGet, "/devices/{id}/telemetry/history?" + q.Encode(), "", sites.DeviceA2.String()},
		{"команды устройства site-A2", http.MethodGet, "/devices/{id}/commands", "", sites.DeviceA2.String()},
		{"подтверждение тревоги site-A2", http.MethodPost, "/alerts/{id}/ack", "", sites.AlertA2.String()},
		{"изменение правила site-A2", http.MethodPatch, "/rules/{id}", `{"value":5000}`, sites.RuleA2.String()},
		{"нераспределённое устройство", http.MethodGet, "/devices/{id}", "", sites.Unassigned.String()},
	}
	for _, p := range probes {
		foreign := as(p.method, strings.Replace(p.path, "{id}", p.foreign, 1), p.body)
		absent := as(p.method, strings.Replace(p.path, "{id}", missing, 1), p.body)
		assertIndistinguishable(t, siteMarker+": "+p.what, foreign, absent)
	}

	// Контроль: ресурсы site-A1 доступны (роль OPERATOR площадки).
	r := as(http.MethodGet, "/devices/"+sites.DeviceA1.String(), "")
	assert.Equal(t, http.StatusOK, r.status, "устройство site-A1: %s", r.body)
	r = as(http.MethodGet, "/devices/"+sites.DeviceA1.String()+"/commands", "")
	assert.Equal(t, http.StatusOK, r.status, "команды устройства site-A1: %s", r.body)
	r = as(http.MethodPost, "/alerts/"+sites.AlertA1.String()+"/ack", "")
	assert.Equal(t, http.StatusOK, r.status, "OPERATOR площадки подтверждает её тревогу: %s", r.body)

	// Перечни — только site-A1, нераспределённые не попадают и по явному
	// includeUnassigned=true.
	for _, l := range []struct{ path, field, want string }{
		{"/devices?includeUnassigned=true", "deviceId", sites.DeviceA1.String()},
		{"/alerts?includeUnassigned=true", "id", sites.AlertA1.String()},
		{"/rules", "id", sites.RuleA1.String()},
		{"/sites", "siteId", sites.SiteA1.String()},
	} {
		r := as(http.MethodGet, l.path, "")
		require.Equal(t, http.StatusOK, r.status, "%s: %s", l.path, r.body)
		assert.Equal(t, []string{l.want}, itemIDs(t, r.body, l.field), "%s: %s — только site-A1", siteMarker, l.path)
	}
}
