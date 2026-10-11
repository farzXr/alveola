package httpin_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	monitoringport "alveola/internal/monitoring/port"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/authz"
)

// FR-57, FR-10a (R1.3.7): перечни тревог, правил и журнала доставки
// сужаются областью действия на сервере. Роль только на площадке A: без
// отбора — площадка A и без нераспределённых (даже с
// includeUnassigned=true); отбор площадки B — пустой перечень без
// обращения к модулю; отбор A и B — только A. Без ролей — 404.
func TestListScopedBySite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, siteA, siteB := uuid.New(), uuid.New(), uuid.New()
	e.roles.EXPECT().Roles(mock.Anything, tenant, mock.Anything).RunAndReturn(
		func(context.Context, uuid.UUID, uuid.UUID) (authz.Roles, error) {
			return authz.Roles{Sites: map[uuid.UUID]authz.SiteRole{siteA: authz.SiteViewer}}, nil
		}).Maybe()
	onlyA := monitoringport.SiteFilter{SiteIDs: []uuid.UUID{siteA}}
	e.rules.EXPECT().ListAlerts(mock.Anything, mock.MatchedBy(func(r monitoringport.ListAlertsRequest) bool {
		return assert.ObjectsAreEqual(onlyA, r.SiteFilter)
	})).Return(monitoringport.ListAlertsResponse{}, nil).Times(2)
	e.rules.EXPECT().ListRules(mock.Anything, mock.MatchedBy(func(r monitoringport.ListRulesRequest) bool {
		return assert.ObjectsAreEqual([]uuid.UUID{siteA}, r.SiteIDs) && !r.IncludeUnassigned
	})).Return(monitoringport.ListRulesResponse{}, nil).Once()
	e.notifications.EXPECT().GetNotificationLog(mock.Anything, mock.MatchedBy(func(r notificationport.GetNotificationLogRequest) bool {
		return assert.ObjectsAreEqual([]uuid.UUID{siteA}, r.SiteFilter.SiteIDs) && !r.SiteFilter.IncludeUnassigned
	})).Return(notificationport.GetNotificationLogResponse{}, nil).Once()
	token := e.idp.Token(t, uuid.New(), tenant)
	org := "/api/v1/organizations/" + tenant.String()

	for _, path := range []string{"/alerts?includeUnassigned=true", "/alerts?siteIds=" + siteA.String() + "," + siteB.String(),
		"/rules", "/notifications/log?includeUnassigned=true"} {
		status, _, body := e.get(t, org+path, token)
		require.Equal(t, http.StatusOK, status, "%s: %s", path, body)
	}
	for _, path := range []string{"/alerts?siteIds=" + siteB.String(), "/rules?siteIds=" + siteB.String(),
		"/notifications/log?siteIds=" + siteB.String()} {
		status, _, body := e.get(t, org+path, token)
		require.Equal(t, http.StatusOK, status, "%s: %s", path, body)
		assert.Contains(t, string(body), `"items":[]`, path)
	}
}

// Участник без ролей (ни организации, ни площадок) перечней организации
// не видит — 404, как чужой организации.
func TestListScoped_NoRolesIsNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.roles.EXPECT().Roles(mock.Anything, mock.Anything, mock.Anything).Return(authz.Roles{}, nil).Maybe()
	tenant := uuid.New()
	for _, path := range []string{"/alerts", "/rules", "/notifications/log"} {
		status, _, _ := e.get(t, "/api/v1/organizations/"+tenant.String()+path, e.idp.Token(t, uuid.New(), tenant))
		assert.Equal(t, http.StatusNotFound, status, path)
	}
}
