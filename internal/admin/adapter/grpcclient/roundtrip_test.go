package grpcclient_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	v1 "alveola/gen/alveola/admin/v1"
	"alveola/internal/admin/adapter/grpcclient"
	"alveola/internal/admin/adapter/grpcin"
	"alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

// fake — все четыре порта: запоминает запрос и отдаёт заданный ответ.
type fake struct {
	asked any
	err   error

	log      port.QueryAdminLogResponse
	activity port.QueryActivityLogResponse
	status   port.GetPlatformStatusResponse
	id       uuid.UUID
}

func (f *fake) RecordAdminAction(_ context.Context, r port.RecordAdminActionRequest) (port.RecordAdminActionResponse, error) {
	f.asked = r
	return port.RecordAdminActionResponse{AuditID: f.id}, f.err
}

func (f *fake) BeginAdminAction(_ context.Context, r port.BeginAdminActionRequest) (port.BeginAdminActionResponse, error) {
	f.asked = r
	return port.BeginAdminActionResponse{CorrelationID: f.id}, f.err
}

func (f *fake) CompleteAdminAction(_ context.Context, r port.CompleteAdminActionRequest) (port.CompleteAdminActionResponse, error) {
	f.asked = r
	return port.CompleteAdminActionResponse{AuditID: f.id}, f.err
}

func (f *fake) QueryAdminLog(_ context.Context, r port.QueryAdminLogRequest) (port.QueryAdminLogResponse, error) {
	f.asked = r
	return f.log, f.err
}

func (f *fake) RecordActivity(_ context.Context, r port.RecordActivityRequest) (port.RecordActivityResponse, error) {
	f.asked = r
	return port.RecordActivityResponse{Duplicate: true}, f.err
}

func (f *fake) QueryActivityLog(_ context.Context, r port.QueryActivityLogRequest) (port.QueryActivityLogResponse, error) {
	f.asked = r
	return f.activity, f.err
}

func (f *fake) RecordPlatformAlert(_ context.Context, r port.RecordPlatformAlertRequest) (port.RecordPlatformAlertResponse, error) {
	f.asked = r
	return port.RecordPlatformAlertResponse{IncidentID: f.id}, f.err
}

func (f *fake) GetPlatformStatus(_ context.Context, r port.GetPlatformStatusRequest) (port.GetPlatformStatusResponse, error) {
	f.asked = r
	return f.status, f.err
}

func (f *fake) DestroyTenantKeys(_ context.Context, r port.DestroyTenantKeysRequest) (port.DestroyTenantKeysResponse, error) {
	f.asked = r
	return port.DestroyTenantKeysResponse{DestroyedVersions: []int32{1, 2, 3}, AuditID: f.id}, f.err
}

var testCfg = config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}

// serve — сервер процесса, как в сервисе admin: журнал операторов и
// состояние платформы без x-tenant-id.
func serve(t *testing.T, f *fake) string {
	t.Helper()
	s := grpcx.NewServer(testCfg, slog.New(slog.DiscardHandler), grpcx.WithoutTenant(grpcin.SystemMethods...))
	grpcin.New(grpcin.Deps{Admin: f, Activity: f, Health: f, Keys: f}).Register(s.Registrar())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	return s.Addr()
}

func dial(t *testing.T, f *fake) *grpcclient.Client {
	t.Helper()
	c, closeConn, err := grpcclient.Dial(serve(t, f), testCfg)
	require.NoError(t, err)
	t.Cleanup(closeConn)
	return c
}

// same сравнивает значения порта поле за полем (моменты — по Equal).
func same(t *testing.T, want, got any) {
	t.Helper()
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("значение изменилось при переходе контракта (-было +стало):\n%s", d)
	}
}

var at = time.Date(2026, 11, 8, 9, 30, 15, 123456789, time.UTC)

// Журнал операторов и уничтожение ключей: запрос доходит до порта
// сервера, ответ — до вызывающего без потерь (R2.5.6).
func TestRoundTrip_PlatformAdmin(t *testing.T) {
	t.Parallel()
	tenant, correlation := uuid.New(), uuid.New()
	operator := port.Actor{Type: port.ActorPlatformOperator, ID: "operator-7"}
	f := &fake{id: uuid.New(), log: port.QueryAdminLogResponse{Page: port.PageResponse{NextCursor: "c2"},
		Entries: []port.AdminLogEntry{
			{AuditID: uuid.New(), TenantID: tenant, TenantName: "Гимназия № 1", Actor: operator,
				Action: port.ActionDeviceForceRebound, TargetType: "device", TargetID: uuid.NewString(),
				ReasonCode: port.ReasonOwnershipTransfer, Phase: port.PhaseBegin, CorrelationID: correlation, OccurredAt: at},
			{AuditID: uuid.New(), TenantID: tenant, Actor: port.Actor{Type: port.ActorSystem, ID: "scheduler.data_deletion"},
				Action: "TENANT_KEYS_DESTROYED", TargetType: "organization", TargetID: tenant.String(),
				ReasonCode: "ORGANIZATION_DELETION_REQUEST", Phase: port.PhaseSingle, CorrelationID: uuid.New(),
				Outcome: port.OutcomeSucceeded, OccurredAt: at.Add(time.Minute)},
		}}}
	c := dial(t, f)
	ctx := t.Context()

	record := port.RecordAdminActionRequest{TenantID: tenant, Actor: operator, Action: port.ActionClientDataViewed,
		TargetType: "device", TargetID: "dev-1", ReasonCode: port.ReasonSupportRequest, Outcome: port.OutcomeSucceeded,
		AfterState: json.RawMessage(`{"organizationId":"x"}`), ReasonDetail: "обращение 42"}
	rec, err := c.RecordAdminAction(ctx, record)
	require.NoError(t, err)
	same(t, record, f.asked)
	same(t, port.RecordAdminActionResponse{AuditID: f.id}, rec)

	// Запись уровня платформы: организации нет, заголовка тоже.
	platform := port.RecordAdminActionRequest{Actor: operator, Action: port.ActionTenantBlocked, TargetType: "platform",
		TargetID: "*", ReasonCode: port.ReasonPermissionDenied, Outcome: port.OutcomeFailed}
	_, err = c.RecordAdminAction(ctx, platform)
	require.NoError(t, err)
	same(t, platform, f.asked)

	begin := port.BeginAdminActionRequest{TenantID: tenant, Actor: operator, Action: port.ActionClaimCodeReset,
		TargetType: "device", TargetID: "dev-2", ReasonCode: port.ReasonSupportRequest,
		BeforeState: json.RawMessage(`{"bindingGeneration":3}`), ReasonDetail: "заявка клиента"}
	started, err := c.BeginAdminAction(ctx, begin)
	require.NoError(t, err)
	same(t, begin, f.asked)
	same(t, port.BeginAdminActionResponse{CorrelationID: f.id}, started)

	complete := port.CompleteAdminActionRequest{CorrelationID: correlation, Outcome: port.OutcomeFailed,
		FailureReason: "устройство не найдено", AfterState: json.RawMessage(`{"organizationId":"y"}`)}
	done, err := c.CompleteAdminAction(ctx, complete)
	require.NoError(t, err)
	same(t, complete, f.asked)
	same(t, port.CompleteAdminActionResponse{AuditID: f.id}, done)

	query := port.QueryAdminLogRequest{TenantID: tenant, Actions: []port.AdminAction{port.ActionTenantBlocked,
		"TENANT_KEYS_DESTROYED"}, ActorID: "operator-7", Range: port.TimeRange{From: at, To: at.Add(time.Hour)},
		Page: port.PageRequest{Cursor: "c1", Limit: 200}}
	log, err := c.QueryAdminLog(ctx, query)
	require.NoError(t, err)
	same(t, query, f.asked)
	same(t, f.log, log)

	destroy := port.DestroyTenantKeysRequest{TenantID: tenant, DestroyedBy: port.KeyDestroyerOperator,
		DestroyedByID: "operator-7", Reason: port.KeyReasonRestoreReplay, DataRequestID: uuid.New()}
	keys, err := c.DestroyTenantKeys(ctx, destroy)
	require.NoError(t, err)
	same(t, destroy, f.asked)
	same(t, port.DestroyTenantKeysResponse{DestroyedVersions: []int32{1, 2, 3}, AuditID: f.id}, keys)
}

// Журнал организации и состояние платформы без потерь.
func TestRoundTrip_ActivityAndHealth(t *testing.T) {
	t.Parallel()
	tenant, user, site := uuid.New(), uuid.New(), uuid.New()
	resolved := at.Add(2 * time.Hour)
	entry := port.ActivityLogEntry{ID: uuid.New(), TenantID: tenant, ActorType: port.ActivityActorUser,
		ActorID: user.String(), Action: port.ActivitySiteRoleGranted, TargetType: port.TargetMember,
		TargetID: uuid.NewString(), SiteID: site, ReasonCode: "OPERATOR", OccurredAt: at}
	f := &fake{id: uuid.New(),
		activity: port.QueryActivityLogResponse{Page: port.PageResponse{NextCursor: "n"}, Entries: []port.ActivityLogEntry{
			entry, {ID: uuid.New(), TenantID: tenant, ActorType: port.ActivityActorSystem, ActorID: "scheduler.retention",
				Action: port.ActivityDeviceCertificateRevoked, TargetType: port.TargetDevice, TargetID: "dev-3",
				OccurredAt: at.Add(time.Second)},
		}},
		status: port.GetPlatformStatusResponse{State: port.StateDegraded, Availability30d: 0.99931,
			Maintenance: &port.MaintenanceWindow{From: at, To: at.Add(time.Hour), Description: "обновление брокера",
				CriticalDeliveryPreserved: true},
			Incidents: []port.PlatformIncident{
				{IncidentID: uuid.New(), Severity: port.SeveritySev2, Summary: "задержка оповещений", StartedAt: at},
				{IncidentID: uuid.New(), Severity: port.SeveritySev1, Summary: "недоступность консоли", StartedAt: at,
					ResolvedAt: &resolved},
			},
			DashboardURL: "https://status.example.org/d/platform"},
	}
	c := dial(t, f)
	ctx := t.Context()

	record := port.RecordActivityRequest{EventID: entry.ID, Entry: entry}
	dup, err := c.RecordActivity(ctx, record)
	require.NoError(t, err)
	same(t, record, f.asked)
	same(t, port.RecordActivityResponse{Duplicate: true}, dup)

	query := port.QueryActivityLogRequest{TenantID: tenant, Actions: []port.ActivityAction{port.ActivityRoleGranted,
		port.ActivityDeviceUnbound}, ActorUserID: user, Range: port.TimeRange{From: at},
		Page: port.PageRequest{Cursor: "c", Limit: 50}}
	log, err := c.QueryActivityLog(ctx, query)
	require.NoError(t, err)
	same(t, query, f.asked)
	same(t, f.activity, log)

	alert := port.RecordPlatformAlertRequest{AlertName: "AL-017", Severity: "critical", Summary: "задержка оповещений",
		Labels:    map[string]string{port.StatusPageLabel: "degraded", port.IncidentSeverityLabel: "sev2"},
		StartedAt: at, ResolvedAt: &resolved}
	inc, err := c.RecordPlatformAlert(ctx, alert)
	require.NoError(t, err)
	same(t, alert, f.asked)
	same(t, port.RecordPlatformAlertResponse{IncidentID: f.id}, inc)

	st, err := c.GetPlatformStatus(ctx, port.GetPlatformStatusRequest{})
	require.NoError(t, err)
	same(t, port.GetPlatformStatusRequest{}, f.asked)
	same(t, f.status, st)
}

// Необязательные поля: оповещение действует, окна обслуживания нет.
func TestRoundTrip_Optional(t *testing.T) {
	t.Parallel()
	f := &fake{status: port.GetPlatformStatusResponse{State: port.StateOperational, Availability30d: 1,
		Incidents: []port.PlatformIncident{}}}
	c := dial(t, f)

	alert := port.RecordPlatformAlertRequest{AlertName: "AL-001", Labels: map[string]string{"team": "core"}, StartedAt: at}
	inc, err := c.RecordPlatformAlert(t.Context(), alert)
	require.NoError(t, err)
	same(t, alert, f.asked)
	assert.Equal(t, uuid.Nil, inc.IncidentID, "оповещение не публикуется")

	st, err := c.GetPlatformStatus(t.Context(), port.GetPlatformStatusRequest{})
	require.NoError(t, err)
	same(t, f.status, st)
}

// Вид ошибки порта переживает границу процесса.
func TestRoundTrip_ErrorKind(t *testing.T) {
	t.Parallel()
	c := dial(t, &fake{err: apperr.New(apperr.NotFound, "начала операции нет")})
	_, err := c.CompleteAdminAction(t.Context(), port.CompleteAdminActionRequest{CorrelationID: uuid.New(),
		Outcome: port.OutcomeSucceeded})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
}

// Методы организации — только с её заголовком, и он обязан совпадать с
// телом; журнал операторов и сводка — без заголовка.
func TestTenantHeader(t *testing.T) {
	t.Parallel()
	f := &fake{}
	conn, err := grpcx.Dial(serve(t, f), testCfg, v1.PlatformAdminService_ServiceDesc.ServiceName)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // конец теста
	rpc := v1.NewPlatformAdminServiceClient(conn)

	ctx := grpcx.WithTenant(t.Context(), uuid.New())
	_, err = rpc.DestroyTenantKeys(ctx, &v1.DestroyTenantKeysRequest{TenantId: uuid.NewString()})
	assert.Equal(t, apperr.Forbidden, apperr.KindOf(err))
	_, err = rpc.RecordActivity(ctx, &v1.RecordActivityRequest{EventId: uuid.NewString(),
		Entry: &v1.ActivityLogEntry{TenantId: uuid.NewString()}})
	assert.Equal(t, apperr.Forbidden, apperr.KindOf(err))
	assert.Nil(t, f.asked, "порт не вызван")

	_, err = rpc.QueryActivityLog(t.Context(), &v1.QueryActivityLogRequest{TenantId: uuid.NewString()})
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err), "без заголовка")

	_, err = rpc.GetPlatformStatus(t.Context(), &v1.GetPlatformStatusRequest{})
	assert.NoError(t, err)
}

// RecordScheduledRun метода порта не имеет — UNIMPLEMENTED. Соединение
// без перехватчиков grpcx: нужен код статуса, а не вид ошибки порта.
func TestUnimplemented(t *testing.T) {
	t.Parallel()
	conn, err := grpc.NewClient(serve(t, &fake{}), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // конец теста
	tenant := uuid.New()
	_, err = v1.NewPlatformAdminServiceClient(conn).RecordScheduledRun(grpcx.WithTenant(t.Context(), tenant),
		&v1.RecordScheduledRunRequest{JobName: "retention", TenantId: tenant.String()})
	assert.Equal(t, codes.Unimplemented, status.Code(err))
}

// Каждое значение перечислений контракта имеет значение порта.
func TestEnums_CoverContract(t *testing.T) {
	t.Parallel()
	for num, name := range v1.AdminAction_name {
		if num != 0 {
			assert.Equal(t, v1.AdminAction(num), grpcin.AdminActions.Wire(grpcin.AdminActions.Port(v1.AdminAction(num))), name)
		}
	}
	for num, name := range v1.ActivityAction_name {
		if num != 0 {
			assert.Equal(t, v1.ActivityAction(num),
				grpcin.ActivityActions.Wire(grpcin.ActivityActions.Port(v1.ActivityAction(num))), name)
		}
	}
	for num, name := range v1.ActionPhase_name {
		if num != 0 {
			assert.Equal(t, v1.ActionPhase(num), grpcin.Phases.Wire(grpcin.Phases.Port(v1.ActionPhase(num))), name)
		}
	}
	for num, name := range v1.ActionOutcome_name {
		if num != 0 {
			assert.Equal(t, v1.ActionOutcome(num), grpcin.Outcomes.Wire(grpcin.Outcomes.Port(v1.ActionOutcome(num))), name)
		}
	}
	for num, name := range v1.PlatformState_name {
		if num != 0 {
			assert.Equal(t, v1.PlatformState(num), grpcin.States.Wire(grpcin.States.Port(v1.PlatformState(num))), name)
		}
	}
}
