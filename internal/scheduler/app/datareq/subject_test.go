package datareq_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	adminport "alveola/internal/admin/port"
	adminmocks "alveola/internal/admin/port/mocks"
	notificationport "alveola/internal/notification/port"
	notificationmocks "alveola/internal/notification/port/mocks"
	"alveola/internal/scheduler/app/datareq"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// FR-48a (R1.5.5): архив субъекта — только его записи: участие, роли на
// площадках, каналы, доставленные ему оповещения, его действия в журнале
// действий организации (R2.7.1 — отбор по субъекту); другие участники и
// оповещения других адресатов в архив не попадают; оглавление называет
// отсутствующее. Ключ архива — внутри префикса организации.
func TestWriteSubject_OnlySubjectRecords(t *testing.T) {
	t.Parallel()
	tenant, user, other, site, request := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().ListMembers(mock.Anything, mock.Anything).Return(tenantport.ListMembersResponse{Members: []tenantport.MembershipInfo{
		{UserID: user, Email: "me@example.test"}, {UserID: other, Email: "other@example.test"}}}, nil).Once()
	tenants.EXPECT().ListSites(mock.Anything, mock.Anything).Return(tenantport.ListSitesResponse{Sites: []tenantport.SiteInfo{
		{SiteID: site, TenantID: tenant, Name: "Корпус"}}}, nil).Once()
	tenants.EXPECT().ListSiteRoles(mock.Anything, mock.Anything).Return(tenantport.ListSiteRolesResponse{Grants: []tenantport.SiteRoleGrantInfo{
		{SiteID: site, UserID: user}, {SiteID: site, UserID: other}}}, nil).Once()
	notifications := notificationmocks.NewNotifications(t)
	notifications.EXPECT().ListContactChannels(mock.Anything, notificationport.ListContactChannelsRequest{TenantID: tenant, UserID: user,
		Page: notificationport.PageRequest{Limit: 200}}).Return(notificationport.ListContactChannelsResponse{
		Channels: []notificationport.ContactChannel{{UserID: user, MaskedAddress: "m***@example.test"}}}, nil).Once()
	notifications.EXPECT().GetNotificationLog(mock.Anything, mock.Anything).Return(notificationport.GetNotificationLogResponse{
		Deliveries: []notificationport.NotificationDelivery{{UserID: user}, {UserID: other}, {}}}, nil).Once()

	activity := adminmocks.NewActivityLog(t)
	activity.EXPECT().QueryActivityLog(mock.Anything, adminport.QueryActivityLogRequest{TenantID: tenant, ActorUserID: user,
		Page: adminport.PageRequest{Limit: 200}}).Return(adminport.QueryActivityLogResponse{Entries: []adminport.ActivityLogEntry{
		{ID: uuid.New(), TenantID: tenant, ActorType: adminport.ActivityActorUser, ActorID: user.String(),
			Action: adminport.ActivityRuleCreated, TargetType: adminport.TargetRule, TargetID: uuid.NewString(), OccurredAt: t0}}}, nil).Once()

	var buf bytes.Buffer
	m, err := datareq.NewExporter(datareq.Sources{Tenants: tenants, Notifications: notifications, Activity: activity}).
		WriteSubject(t.Context(), &buf, tenant, user, request, t0)
	require.NoError(t, err)
	assert.Equal(t, datareq.SubjectExportFormat, m.Format)
	records := map[string]int64{}
	for _, f := range m.Files {
		records[f.Name] = f.Records
	}
	assert.Equal(t, map[string]int64{"membership.json": 1, "site_roles.json": 1, "contact_channels.json": 1,
		"notification_log.json": 1, "activity_log.json": 1}, records)
	assert.Len(t, m.Omitted, 1)

	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	require.NoError(t, err)
	files := map[string][]byte{}
	for _, f := range zr.File {
		r, err := f.Open()
		require.NoError(t, err)
		files[f.Name], err = io.ReadAll(r)
		require.NoError(t, err)
		require.NoError(t, r.Close())
	}
	assert.Contains(t, string(files["membership.json"]), "me@example.test")
	assert.NotContains(t, string(files["membership.json"]), "other@example.test")
	var manifest datareq.Manifest
	require.NoError(t, json.Unmarshal(files["manifest.json"], &manifest))
	assert.Equal(t, request, manifest.RequestID)
	assert.Equal(t, "exports/"+tenant.String()+"/subjects/"+user.String()+"/"+request.String()+".zip",
		datareq.SubjectArchiveKey(tenant, user, request))
}
