//go:build integration

package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/tenant/port"
)

// setSiteLimit — предел площадок организации n индивидуальным расширением
// (у пробного тарифа — одна площадка, 14-pricing-model.md, раздел 2).
func setSiteLimit(t *testing.T, e *env, tenant uuid.UUID, n int) {
	t.Helper()
	adminExec(t, e, `
		UPDATE tenants.tenants
		SET custom_limit_override = jsonb_build_object(
		    'site_limit', $2::int, 'reason_code', 'TEST',
		    'granted_by', jsonb_build_object('type', 'PLATFORM_OPERATOR', 'id', 'test'),
		    'expires_at', $3::timestamptz)
		WHERE tenant_id = $1`, tenant, n, e.clock.Now().Add(24*time.Hour))
}

func createSite(t *testing.T, e *env, tenant uuid.UUID, name string) port.SiteInfo {
	t.Helper()
	resp, err := e.svc.CreateSite(t.Context(), port.CreateSiteRequest{TenantID: tenant, Name: name, CreatedByUserID: uuid.New()})
	require.NoError(t, err)
	return resp.Site
}

// FR-53, US-206 (уровень модуля): площадка создаётся в организации под
// RLS, имя уникально в организации (409), в той же транзакции —
// отношение site:S#organization для движка авторизации; предел площадок
// тарифа — 429 quota-exceeded с ресурсом sites (FR-11a), занятое — в
// отчёте об использовании.
func TestCreateSite_UniqueNameQuotaRelation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tn := register(t, e, uuid.New())

	a := createSite(t, e, tn.TenantID, "  Корпус А ")
	assert.Equal(t, "Корпус А", a.Name, "пробелы по краям отброшены")
	assert.Equal(t, byte(7), byte(a.SiteID.Version()))
	assert.NotEmpty(t, a.ETag)
	assertRelation(t, adminConn(t, e), tn.TenantID, relation.SiteOrganizationKey(a.SiteID), "WRITE",
		`{"write":{"entity":{"type":"site","id":"`+a.SiteID.String()+`"},"relation":"organization",
		  "subject":{"type":"organization","id":"`+tn.TenantID.String()+`"}}}`)

	_, err := e.svc.CreateSite(ctx, port.CreateSiteRequest{TenantID: tn.TenantID, Name: "Корпус Б"})
	q, ok := apperr.QuotaOf(err)
	require.True(t, ok, "у пробного тарифа одна площадка: %v", err)
	assert.Equal(t, apperr.Quota{Resource: "sites", Current: 1, Limit: 1}, q)

	setSiteLimit(t, e, tn.TenantID, 3)
	_, err = e.svc.CreateSite(ctx, port.CreateSiteRequest{TenantID: tn.TenantID, Name: "Корпус А"})
	assert.True(t, apperr.Is(err, apperr.Conflict), "имя занято: %v", err)
	assert.NotEmpty(t, apperr.DetailOf(err))
	_, err = e.svc.CreateSite(ctx, port.CreateSiteRequest{TenantID: tn.TenantID, Name: "   "})
	require.True(t, apperr.Is(err, apperr.Invalid))
	assert.Equal(t, "/name", apperr.ViolationsOf(err)[0].Pointer)
	createSite(t, e, tn.TenantID, "Корпус Б")

	other := register(t, e, uuid.New())
	createSite(t, e, other.TenantID, "Корпус А") // имя уникально в организации, а не глобально

	usage, err := e.svc.GetUsageReport(ctx, port.GetUsageReportRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, int32(2), usage.Usage.Sites.Current)
	assert.Equal(t, int32(3), usage.Usage.Sites.Limit)

	_, err = e.svc.GetSite(ctx, port.GetSiteRequest{TenantID: other.TenantID, SiteID: a.SiteID})
	assert.True(t, apperr.Is(err, apperr.NotFound), "площадка чужой организации — 404")
}

// Переименование — с версией (If-Match): чужая версия — 412, занятое имя —
// 409, без описания — описание не меняется, пустое — очищается.
func TestRenameSite_Versioned(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tn := register(t, e, uuid.New())
	setSiteLimit(t, e, tn.TenantID, 5)
	a := createSite(t, e, tn.TenantID, "Корпус А")
	createSite(t, e, tn.TenantID, "Корпус Б")

	desc := "Главное здание"
	resp, err := e.svc.RenameSite(ctx, port.RenameSiteRequest{TenantID: tn.TenantID, SiteID: a.SiteID, Name: "Корпус А1",
		Description: &desc, IfMatch: a.ETag})
	require.NoError(t, err)
	assert.Equal(t, "Корпус А1", resp.Site.Name)
	assert.Equal(t, desc, resp.Site.Description)
	assert.NotEqual(t, a.ETag, resp.Site.ETag)

	_, err = e.svc.RenameSite(ctx, port.RenameSiteRequest{TenantID: tn.TenantID, SiteID: a.SiteID, Name: "Корпус А2",
		IfMatch: a.ETag})
	assert.True(t, apperr.Is(err, apperr.PreconditionFailed), "устаревшая версия: %v", err)

	_, err = e.svc.RenameSite(ctx, port.RenameSiteRequest{TenantID: tn.TenantID, SiteID: a.SiteID, Name: "Корпус Б",
		IfMatch: resp.Site.ETag})
	assert.True(t, apperr.Is(err, apperr.Conflict), "имя занято: %v", err)

	kept, err := e.svc.RenameSite(ctx, port.RenameSiteRequest{TenantID: tn.TenantID, SiteID: a.SiteID, Name: "Корпус А3",
		IfMatch: resp.Site.ETag})
	require.NoError(t, err)
	assert.Equal(t, desc, kept.Site.Description, "описание не задано — не меняется")
	empty := ""
	cleared, err := e.svc.RenameSite(ctx, port.RenameSiteRequest{TenantID: tn.TenantID, SiteID: a.SiteID, Name: "Корпус А3",
		Description: &empty, IfMatch: kept.Site.ETag})
	require.NoError(t, err)
	assert.Empty(t, cleared.Site.Description)

	got, err := e.svc.GetSite(ctx, port.GetSiteRequest{TenantID: tn.TenantID, SiteID: a.SiteID})
	require.NoError(t, err)
	assert.Equal(t, cleared.Site.ETag, got.Site.ETag)
}

// FR-59, US-206: удаление площадки с закреплёнными устройствами и
// правилами площадки отклоняется с ПЕРЕЧНЕМ удерживающих ресурсов, и
// площадка остаётся действующей; без ссылок — удаляется вместе со всеми
// отношениями в движке (запись RELATION с удалением site:S#*).
func TestDeleteSite_FR59(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tn := register(t, e, uuid.New())
	site := createSite(t, e, tn.TenantID, "Корпус А")
	d1, d2, rule := uuid.New(), uuid.New(), uuid.New()
	e.devices.place(site.SiteID, d1, d2)
	e.rules.mu.Lock()
	e.rules.onSite[site.SiteID] = []uuid.UUID{rule}
	e.rules.mu.Unlock()

	got, err := e.svc.GetSite(ctx, port.GetSiteRequest{TenantID: tn.TenantID, SiteID: site.SiteID})
	require.NoError(t, err)
	assert.Equal(t, int32(2), got.Site.DeviceCount, "число закреплённых — от Device Identity")

	_, err = e.svc.DeleteSite(ctx, port.DeleteSiteRequest{TenantID: tn.TenantID, SiteID: site.SiteID})
	require.True(t, apperr.Is(err, apperr.Conflict), "%v", err)
	refs, ok := apperr.ReferencesOf(err)
	require.True(t, ok)
	assert.ElementsMatch(t, []apperr.Reference{{Type: "device", ID: d1.String()}, {Type: "device", ID: d2.String()},
		{Type: "rule", ID: rule.String()}}, refs)
	_, err = e.svc.GetSite(ctx, port.GetSiteRequest{TenantID: tn.TenantID, SiteID: site.SiteID})
	require.NoError(t, err, "отказ снимает архивацию: площадка действующая")

	e.devices.place(site.SiteID)
	e.rules.mu.Lock()
	delete(e.rules.onSite, site.SiteID)
	e.rules.mu.Unlock()
	resp, err := e.svc.DeleteSite(ctx, port.DeleteSiteRequest{TenantID: tn.TenantID, SiteID: site.SiteID})
	require.NoError(t, err)
	assert.True(t, resp.Deleted)
	_, err = e.svc.GetSite(ctx, port.GetSiteRequest{TenantID: tn.TenantID, SiteID: site.SiteID})
	assert.True(t, apperr.Is(err, apperr.NotFound))
	assertRelation(t, adminConn(t, e), tn.TenantID, relation.SiteOrganizationKey(site.SiteID), "DELETE",
		`{"delete":{"entity_type":"site","entity_ids":["`+site.SiteID.String()+`"]}}`)
	_, err = e.svc.DeleteSite(ctx, port.DeleteSiteRequest{TenantID: tn.TenantID, SiteID: site.SiteID})
	assert.True(t, apperr.Is(err, apperr.NotFound), "повторное удаление — 404")

	// Имя удалённой площадки свободно, место в пределе — тоже.
	createSite(t, e, tn.TenantID, "Корпус А")
}

// Перечень — по имени постранично; SiteIDs сужает перечень (область
// действия роли площадки, FR-10a); архивированная (удаляемая) не видна ни
// перечню, ни источнику принадлежности решений о доступе.
func TestListSites_PagesScopeAndLocator(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tn := register(t, e, uuid.New())
	setSiteLimit(t, e, tn.TenantID, 10)
	names := []string{"Склад", "Корпус Б", "Корпус А"}
	ids := map[string]uuid.UUID{}
	for _, n := range names {
		ids[n] = createSite(t, e, tn.TenantID, n).SiteID
	}
	first, err := e.svc.ListSites(ctx, port.ListSitesRequest{TenantID: tn.TenantID, Page: port.PageRequest{Limit: 2}})
	require.NoError(t, err)
	require.Len(t, first.Sites, 2)
	assert.Equal(t, "Корпус А", first.Sites[0].Name)
	assert.Equal(t, "Корпус Б", first.Sites[1].Name)
	require.NotEmpty(t, first.Page.NextCursor)
	second, err := e.svc.ListSites(ctx, port.ListSitesRequest{TenantID: tn.TenantID,
		Page: port.PageRequest{Limit: 2, Cursor: first.Page.NextCursor}})
	require.NoError(t, err)
	require.Len(t, second.Sites, 1)
	assert.Equal(t, "Склад", second.Sites[0].Name)
	assert.Empty(t, second.Page.NextCursor)

	scoped, err := e.svc.ListSites(ctx, port.ListSitesRequest{TenantID: tn.TenantID, SiteIDs: []uuid.UUID{ids["Склад"]}})
	require.NoError(t, err)
	require.Len(t, scoped.Sites, 1)
	assert.Equal(t, ids["Склад"], scoped.Sites[0].SiteID)
	none, err := e.svc.ListSites(ctx, port.ListSitesRequest{TenantID: tn.TenantID, SiteIDs: []uuid.UUID{}})
	require.NoError(t, err)
	assert.Empty(t, none.Sites, "пустая область — пустой перечень")

	locator := e.svc.SiteLocator()
	_, found, err := locator.Locate(ctx, tn.TenantID, authz.Site(ids["Склад"]))
	require.NoError(t, err)
	assert.True(t, found)
	_, found, err = locator.Locate(ctx, uuid.New(), authz.Site(ids["Склад"]))
	require.NoError(t, err)
	assert.False(t, found, "чужая организация")

	require.NoError(t, e.pool.InTenantTx(ctx, tn.TenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE tenants.sites SET archived_at = now() WHERE site_id = $1`, ids["Склад"])
		return err
	}))
	_, found, err = locator.Locate(context.Background(), tn.TenantID, authz.Site(ids["Склад"]))
	require.NoError(t, err)
	assert.False(t, found, "удаляемая площадка новых ссылок не принимает")
	all, err := e.svc.ListSites(ctx, port.ListSitesRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Len(t, all.Sites, 2)
}
