package recipients_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"alveola/internal/notification/app/recipients"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

type members []tenantport.MembershipInfo

func (m members) ListMembers(context.Context, tenantport.ListMembersRequest) (tenantport.ListMembersResponse, error) {
	return tenantport.ListMembersResponse{Members: m}, nil
}

type channels struct{}

func (channels) SyncAccountEmail(_ context.Context, tenantID, userID uuid.UUID, _ string) (domain.ContactChannel, error) {
	return domain.ContactChannel{ID: userID, TenantID: tenantID, UserID: userID, Channel: domain.ChannelEmail}, nil
}

func (channels) VerifiedChannels(context.Context, uuid.UUID, uuid.UUID, domain.Channel) ([]domain.ContactChannel, error) {
	return nil, nil
}

// scope — обратный запрос движка: subjects либо ошибка err; calls —
// число обращений.
type scope struct {
	subjects []uuid.UUID
	err      error
	calls    int
	got      authz.Resource
}

func (s *scope) Subjects(_ context.Context, _ uuid.UUID, p authz.Permission, r authz.Resource) ([]uuid.UUID, error) {
	s.calls++
	s.got = r
	if p != authz.PermView {
		return nil, errors.New("ожидалось право view")
	}
	return s.subjects, s.err
}

func userIDs(rs []recipients.Recipient) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.UserID)
	}
	return out
}

// fixture — владелец (роль организации), инженер площадки A (без роли
// организации), исключённый участник и участник другой площадки.
type fixture struct {
	tenant, siteA                     uuid.UUID
	owner, engineerA, engineerB, gone uuid.UUID
	members                           members
}

func newFixture() fixture {
	f := fixture{tenant: uuid.New(), siteA: uuid.New(), owner: uuid.New(), engineerA: uuid.New(), engineerB: uuid.New(),
		gone: uuid.New()}
	f.members = members{
		{UserID: f.owner, Email: "owner@example.test", Role: tenantport.RoleOwner, Status: tenantport.MemberStatusActive},
		{UserID: f.engineerA, Email: "a@example.test", Status: tenantport.MemberStatusActive},
		{UserID: f.engineerB, Email: "b@example.test", Status: tenantport.MemberStatusActive},
	}
	return f
}

func newSelector(t *testing.T, f fixture, s *scope, mp *sdkmetric.MeterProvider) *recipients.Selector {
	t.Helper()
	sel, err := recipients.New(recipients.Deps{Members: f.members, Channels: channels{}, Scope: s, MeterProvider: mp,
		Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	return sel
}

// FR-58, US-605: тревога площадки A — адресаты, названные движком,
// пересечённые с участниками (исключённый, которого движок ещё называет,
// оповещения не получает); инженер площадки B — нет. Тревога
// нераспределённого устройства — только роли уровня организации, без
// обращения к движку (FR-10a).
func TestSelect_ScopedBySite(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &scope{subjects: []uuid.UUID{f.owner, f.engineerA, f.gone}}
	sel := newSelector(t, f, s, sdkmetric.NewMeterProvider())

	rs, err := sel.Select(t.Context(), domain.AlertRef{TenantID: f.tenant, SiteID: f.siteA, DeviceID: uuid.New()})
	require.NoError(t, err)
	assert.ElementsMatch(t, []uuid.UUID{f.owner, f.engineerA}, userIDs(rs))
	assert.Equal(t, authz.Site(f.siteA), s.got, "обратный запрос — по площадке тревоги")
	assert.Equal(t, 1, s.calls, "один вызов на тревогу")

	rs, err = sel.Select(t.Context(), domain.AlertRef{TenantID: f.tenant, DeviceID: uuid.New()})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{f.owner}, userIDs(rs), "нераспределённое устройство — только роли организации")
	assert.Equal(t, 1, s.calls, "без обращения к движку")
}

// R-7: движок недоступен — оповещение получают роли уровня организации,
// роли площадок — нет; счётчик деградации растёт. Иная ошибка обратного
// запроса (дефект сборки) — ошибка отбора: событие повторится.
func TestSelect_EngineDownDegradesToOrgRoles(t *testing.T) {
	t.Parallel()
	f := newFixture()
	reader := sdkmetric.NewManualReader()
	s := &scope{err: apperr.Wrap(apperr.Unavailable, errors.New("permify недоступен"))}
	sel := newSelector(t, f, s, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))

	rs, err := sel.Select(t.Context(), domain.AlertRef{TenantID: f.tenant, SiteID: f.siteA, DeviceID: uuid.New()})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{f.owner}, userIDs(rs))
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	var degraded int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == recipients.DegradedMetric {
				for _, dp := range sum.DataPoints {
					degraded += dp.Value
				}
			}
		}
	}
	assert.Equal(t, int64(1), degraded)

	s.err = authz.ErrNoRoleLister
	_, err = sel.Select(t.Context(), domain.AlertRef{TenantID: f.tenant, SiteID: f.siteA, DeviceID: uuid.New()})
	assert.ErrorIs(t, err, authz.ErrNoRoleLister)
}
