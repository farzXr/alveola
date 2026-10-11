package httpin_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/platform/authz"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// US-904, FR-10a (Gateway, R1.3.8): перечни дашборда роли площадки —
// устройства, состояния, текущие показания и площадки — получают отбор
// её площадок без нераспределённых, даже с includeUnassigned=true; отбор
// чужой площадки — пустой перечень без обращения к модулям.
func TestDashboardScopedBySite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, siteA, siteB := uuid.New(), uuid.New(), uuid.New()
	e.roles.EXPECT().Roles(mock.Anything, tenant, mock.Anything).
		Return(authz.Roles{Sites: map[uuid.UUID]authz.SiteRole{siteA: authz.SiteViewer}}, nil).Maybe()
	onlyA := deviceport.SiteFilter{SiteIDs: []uuid.UUID{siteA}}
	e.devices.EXPECT().ListDevices(mock.Anything, mock.MatchedBy(func(r deviceport.ListDevicesRequest) bool {
		return assert.ObjectsAreEqual(onlyA, r.SiteFilter)
	})).Return(deviceport.ListDevicesResponse{}, nil).Times(2)
	e.port.EXPECT().GetLatestReadings(mock.Anything, mock.MatchedBy(func(r aggregationport.GetLatestReadingsRequest) bool {
		return assert.ObjectsAreEqual([]uuid.UUID{siteA}, r.SiteFilter.SiteIDs) && !r.SiteFilter.IncludeUnassigned
	})).Return(aggregationport.GetLatestReadingsResponse{}, nil).Once()
	e.tenants.EXPECT().ListSites(mock.Anything, mock.MatchedBy(func(r tenantport.ListSitesRequest) bool {
		return assert.ObjectsAreEqual([]uuid.UUID{siteA}, r.SiteIDs)
	})).Return(tenantport.ListSitesResponse{}, nil).Once()
	token := e.idp.Token(t, uuid.New(), tenant)
	org := "/api/v1/organizations/" + tenant.String()

	for _, path := range []string{"/devices?includeUnassigned=true", "/devices/status", "/telemetry/latest?includeUnassigned=true",
		"/sites"} {
		status, _, body := e.get(t, org+path, token)
		require.Equal(t, http.StatusOK, status, "%s: %s", path, body)
	}
	for _, path := range []string{"/devices?siteIds=" + siteB.String(), "/devices/status?siteIds=" + siteB.String(),
		"/telemetry/latest?siteIds=" + siteB.String()} {
		status, _, body := e.get(t, org+path, token)
		require.Equal(t, http.StatusOK, status, "%s: %s", path, body)
		assert.Contains(t, string(body), `"items":[]`, path)
	}
}
