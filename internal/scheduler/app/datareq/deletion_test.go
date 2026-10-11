package datareq_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	adminport "alveola/internal/admin/port"
	adminmocks "alveola/internal/admin/port/mocks"
	deviceport "alveola/internal/device/identity/port"
	devicemocks "alveola/internal/device/identity/port/mocks"
	runtimeport "alveola/internal/device/runtime/port"
	runtimemocks "alveola/internal/device/runtime/port/mocks"
	identityport "alveola/internal/identity/port"
	identitymocks "alveola/internal/identity/port/mocks"
	monitoringport "alveola/internal/monitoring/port"
	monitoringmocks "alveola/internal/monitoring/port/mocks"
	notificationport "alveola/internal/notification/port"
	notificationmocks "alveola/internal/notification/port/mocks"
	"alveola/internal/platform/clock"
	"alveola/internal/scheduler/app/cleanup"
	"alveola/internal/scheduler/app/datareq"
	"alveola/internal/scheduler/app/datareq/mocks"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	aggregationmocks "alveola/internal/telemetry/aggregation/port/mocks"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// saga — сага над моками владельцев данных: заявка хранится в памяти
// мока порта tenant, как у настоящего владельца записи; fail — отказ
// шага по имени.
type saga struct {
	clock    *clock.Fake
	owners   datareq.Owners
	request  tenantport.DataRequestInfo
	statuses []tenantport.DataRequestStatus
	calls    []string
	fail     map[string]error
	pending  int64
	// journal, keyRequests — записи журнала уничтожений и запросы
	// уничтожения ключей (R1.5.4).
	journal     []datareq.KeyDestruction
	keyRequests []adminport.DestroyTenantKeysRequest
}

func (s *saga) step(name string) error {
	s.calls = append(s.calls, name)
	return s.fail[name]
}

func newSaga(t *testing.T) *saga {
	t.Helper()
	s := &saga{clock: clock.NewFake(t0), fail: map[string]error{}}
	s.request = tenantport.DataRequestInfo{RequestID: uuid.New(), TenantID: uuid.New(), Kind: tenantport.DataRequestDeletion,
		Status: tenantport.DataRequestPending, RequestedAt: t0, DueAt: t0.Add(30 * 24 * time.Hour)}
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetDataRequest(mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, tenantport.GetDataRequestRequest) (tenantport.GetDataRequestResponse, error) {
			return tenantport.GetDataRequestResponse{Request: s.request}, nil
		}).Maybe()
	tenants.EXPECT().UpdateDataRequestStatus(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, u tenantport.UpdateDataRequestStatusRequest) (tenantport.UpdateDataRequestStatusResponse, error) {
			s.request.Status, s.request.Steps, s.request.FailureReason = u.Status, u.Steps, u.FailureReason
			s.statuses = append(s.statuses, u.Status)
			return tenantport.UpdateDataRequestStatusResponse{Request: s.request}, nil
		}).Maybe()
	tenants.EXPECT().PurgeTenantData(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, r tenantport.PurgeTenantDataRequest) (tenantport.PurgeTenantDataResponse, error) {
			return tenantport.PurgeTenantDataResponse{}, s.step("tenant:" + string(r.Part))
		}).Maybe()
	devices := devicemocks.NewDeviceRegistry(t)
	devices.EXPECT().PurgeTenantData(mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, deviceport.PurgeTenantDataRequest) (deviceport.PurgeTenantDataResponse, error) {
			return deviceport.PurgeTenantDataResponse{}, s.step("devices")
		}).Maybe()
	runtime := runtimemocks.NewDeviceRuntime(t)
	runtime.EXPECT().PurgeTenantData(mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, runtimeport.PurgeTenantDataRequest) (runtimeport.PurgeTenantDataResponse, error) {
			return runtimeport.PurgeTenantDataResponse{}, s.step("device_commands")
		}).Maybe()
	telemetry := aggregationmocks.NewTelemetryAggregation(t)
	telemetry.EXPECT().PurgeTenantData(mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, aggregationport.PurgeTenantDataRequest) (aggregationport.PurgeTenantDataResponse, error) {
			return aggregationport.PurgeTenantDataResponse{}, s.step("telemetry")
		}).Maybe()
	rules := monitoringmocks.NewMonitoringRules(t)
	rules.EXPECT().PurgeTenantData(mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, monitoringport.PurgeTenantDataRequest) (monitoringport.PurgeTenantDataResponse, error) {
			return monitoringport.PurgeTenantDataResponse{}, s.step("monitoring")
		}).Maybe()
	notifications := notificationmocks.NewNotifications(t)
	notifications.EXPECT().PurgeTenantData(mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, notificationport.PurgeTenantDataRequest) (notificationport.PurgeTenantDataResponse, error) {
			return notificationport.PurgeTenantDataResponse{}, s.step("notifications")
		}).Maybe()
	notifications.EXPECT().PurgeUserData(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, r notificationport.PurgeUserDataRequest) (notificationport.PurgeUserDataResponse, error) {
			return notificationport.PurgeUserDataResponse{}, s.step("subject:notifications:" + r.UserID.String())
		}).Maybe()
	identity := identitymocks.NewIdentity(t)
	identity.EXPECT().DeleteUser(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, r identityport.DeleteUserRequest) (identityport.DeleteUserResponse, error) {
			return identityport.DeleteUserResponse{Deleted: true}, s.step("subject:identity:" + r.UserID.String())
		}).Maybe()
	identity.EXPECT().DeleteByTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, identityport.DeleteByTenantRequest) (identityport.DeleteByTenantResponse, error) {
			return identityport.DeleteByTenantResponse{}, s.step("identity")
		}).Maybe()
	archives := mocks.NewArchives(t)
	archives.EXPECT().RemovePrefix(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, prefix string) (int, error) {
			if prefix == datareq.TenantPrefix(s.request.TenantID) {
				return 1, s.step("exports")
			}
			return 1, s.step("subject:exports:" + prefix)
		}).Maybe()
	outbox := mocks.NewOutboxEraser(t)
	outbox.EXPECT().PurgeTenant(mock.Anything, s.request.TenantID).RunAndReturn(
		func(context.Context, uuid.UUID) (int64, int64, error) { return 3, s.pending, s.step("outbox") }).Maybe()
	journal := mocks.NewKeyJournal(t)
	journal.EXPECT().Record(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, e datareq.KeyDestruction) error {
			s.journal = append(s.journal, e)
			return s.step("journal")
		}).Maybe()
	keys := adminmocks.NewKeyDestruction(t)
	keys.EXPECT().DestroyTenantKeys(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req adminport.DestroyTenantKeysRequest) (adminport.DestroyTenantKeysResponse, error) {
			s.keyRequests = append(s.keyRequests, req)
			return adminport.DestroyTenantKeysResponse{DestroyedVersions: []int32{1}}, s.step("tenant_keys")
		}).Maybe()
	s.owners = datareq.Owners{Tenants: tenants, Devices: devices, Runtime: runtime, Telemetry: telemetry, Rules: rules,
		Notifications: notifications, Identity: identity, Archives: archives, Outbox: outbox, Keys: keys, Journal: journal}
	return s
}

func (s *saga) deleter() *datareq.Deleter {
	return datareq.NewDeleter(s.owners, datareq.QuietPeriod, s.clock, slog.New(slog.DiscardHandler))
}

func (s *saga) args() datareq.DeleteArgs {
	return datareq.DeleteArgs{RequestID: s.request.RequestID, TenantID: s.request.TenantID}
}

func (s *saga) statusOf(owner string) tenantport.DeletionStep {
	for _, st := range s.request.Steps {
		if st.Owner == owner {
			return st
		}
	}
	return tenantport.DeletionStep{}
}

// US-205 (удаление), FR-47: шаги — по владельцам данных в порядке саги
// (устройства первыми, показания — после тишины приёма), каждый
// отмечается в заявке; без движка авторизации шаг authz — SKIPPED;
// заявка — COMPLETED только после всех шагов.
func TestDelete_AllStepsInOrder(t *testing.T) {
	t.Parallel()
	s := newSaga(t)
	d := s.deleter()
	assert.Equal(t, []string{"devices", "device_commands", "telemetry", "monitoring", "notifications", "sites", "authz",
		"organization", "identity", "exports", "outbox", "tenant_keys"}, d.Steps())

	// Первый прогон: показания ждут тишины после отвязки устройств.
	_, err := d.Delete(t.Context(), s.args(), fence(t), false)
	after, wait := datareq.NotReady(err)
	require.True(t, wait, "%v", err)
	assert.Equal(t, datareq.QuietPeriod, after)
	assert.Equal(t, []string{"devices", "device_commands"}, s.calls)
	assert.Equal(t, tenantport.DeletionStepDone, s.statusOf("devices").Status)
	assert.Equal(t, tenantport.DeletionStepPending, s.statusOf("telemetry").Status)
	assert.Equal(t, tenantport.DataRequestInProgress, s.request.Status)

	// Через тишину: остальные шаги; выполненные не повторяются.
	s.clock.Advance(datareq.QuietPeriod)
	_, err = d.Delete(t.Context(), s.args(), fence(t), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"devices", "device_commands", "telemetry", "monitoring", "notifications", "tenant:SITES",
		"tenant:ORGANIZATION", "identity", "exports", "outbox", "journal", "tenant_keys"}, s.calls)
	assert.Equal(t, tenantport.DeletionStepSkipped, s.statusOf("authz").Status, "встроенный движок")
	assert.Equal(t, tenantport.DataRequestCompleted, s.request.Status)
	for _, st := range s.request.Steps {
		assert.NotNil(t, st.CompletedAt, st.Owner)
	}

	// Повтор задания после исполнения — ничего не делает.
	_, err = d.Delete(t.Context(), s.args(), fence(t), false)
	require.NoError(t, err)
	assert.Len(t, s.calls, 12)
}

// Отказ шага — повтор с попыткой и причиной в заявке, заявка
// IN_PROGRESS (сага только вперёд, allOrNothingRule); последняя попытка —
// шаг и заявка FAILED; возобновление начинает с прерванного шага.
func TestDelete_FailureAndResume(t *testing.T) {
	t.Parallel()
	s := newSaga(t)
	s.request.Steps = []tenantport.DeletionStep{{Owner: "devices", Status: tenantport.DeletionStepDone, Attempts: 1,
		CompletedAt: new(t0.Add(-time.Hour))}}
	s.fail["monitoring"] = errors.New("база недоступна")
	d := s.deleter()

	_, err := d.Delete(t.Context(), s.args(), fence(t), false)
	require.Error(t, err)
	assert.Equal(t, tenantport.DataRequestInProgress, s.request.Status)
	assert.Equal(t, int32(1), s.statusOf("monitoring").Attempts)
	assert.Equal(t, "база недоступна", s.statusOf("monitoring").FailureReason)
	assert.NotContains(t, s.calls, "notifications", "после отказа шаги не идут")

	_, err = d.Delete(t.Context(), s.args(), fence(t), true)
	require.NoError(t, err, "последняя попытка завершает задание")
	assert.Equal(t, tenantport.DataRequestFailed, s.request.Status)
	assert.Equal(t, tenantport.DeletionStepFailed, s.statusOf("monitoring").Status)
	assert.Contains(t, s.request.FailureReason, "monitoring")

	// Возобновление (alveola data retry): заявка снова IN_PROGRESS, шаг
	// повторяется с прежним числом попыток.
	s.request.Status = tenantport.DataRequestInProgress
	delete(s.fail, "monitoring")
	s.calls = nil
	_, err = d.Delete(t.Context(), s.args(), fence(t), false)
	require.NoError(t, err)
	assert.Equal(t, "monitoring", s.calls[0], "выполненные шаги не повторяются")
	assert.Equal(t, int32(3), s.statusOf("monitoring").Attempts)
	assert.Equal(t, tenantport.DataRequestCompleted, s.request.Status)
}

// Неопубликованные события организации (отвязка ещё не дошла до отзыва
// сертификата) — шаг outbox ждёт; выгрузка и чужой вид заявки сагой не
// исполняются.
func TestDelete_OutboxWaitsForPending(t *testing.T) {
	t.Parallel()
	s := newSaga(t)
	s.request.Steps = []tenantport.DeletionStep{{Owner: "devices", Status: tenantport.DeletionStepDone, Attempts: 1,
		CompletedAt: new(t0.Add(-time.Hour))}}
	s.pending = 2
	d := s.deleter()
	_, err := d.Delete(t.Context(), s.args(), fence(t), false)
	_, wait := datareq.NotReady(err)
	require.True(t, wait)
	assert.Equal(t, tenantport.DeletionStepPending, s.statusOf("outbox").Status)
	assert.Equal(t, tenantport.DeletionStepDone, s.statusOf("exports").Status)

	s.request.Kind = tenantport.DataRequestExport
	s.calls = nil
	_, err = d.Delete(t.Context(), s.args(), fence(t), false)
	require.NoError(t, err)
	assert.Empty(t, s.calls)
}

// Движок авторизации Permify: шаг authz удаляет отношения организации, а
// шаг outbox после опустошения очереди повторяет очистку — запись
// отношения, опубликованная между шагами, не оставляет кортежей.
func TestDelete_RelationsSweptAfterOutbox(t *testing.T) {
	t.Parallel()
	s := newSaga(t)
	s.request.Steps = []tenantport.DeletionStep{{Owner: "devices", Status: tenantport.DeletionStepDone, Attempts: 1,
		CompletedAt: new(t0.Add(-time.Hour))}}
	relations := mocks.NewRelationsPurger(t)
	relations.EXPECT().PurgeTenant(mock.Anything, s.request.TenantID).RunAndReturn(
		func(context.Context, uuid.UUID) (int, error) { return 2, s.step("authz") }).Times(2)
	s.owners.Relations = relations
	_, err := s.deleter().Delete(t.Context(), s.args(), fence(t), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"device_commands", "telemetry", "monitoring", "notifications", "tenant:SITES", "authz",
		"tenant:ORGANIZATION", "identity", "exports", "outbox", "authz", "journal", "tenant_keys"}, s.calls)
	assert.Equal(t, tenantport.DeletionStepDone, s.statusOf("authz").Status)
	assert.Equal(t, tenantport.DataRequestCompleted, s.request.Status)
}

// FR-47a (R1.5.4): ключи организации уничтожаются последним шагом —
// сначала запись в журнал уничтожений вне базы (организация, заявка,
// срок), затем уничтожение с субъектом «сага» и основанием «заявка на
// удаление»; без журнала ключ не уничтожается — шаг отказывает.
func TestDelete_TenantKeysAfterJournal(t *testing.T) {
	t.Parallel()
	s := newSaga(t)
	s.request.Steps = []tenantport.DeletionStep{{Owner: "devices", Status: tenantport.DeletionStepDone, Attempts: 1,
		CompletedAt: new(t0.Add(-time.Hour))}}
	_, err := s.deleter().Delete(t.Context(), s.args(), fence(t), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"journal", "tenant_keys"}, s.calls[len(s.calls)-2:], "журнал — до уничтожения")
	require.Len(t, s.journal, 1)
	assert.Equal(t, datareq.KeyDestruction{TenantID: s.request.TenantID, RequestID: s.request.RequestID,
		RequestedAt: t0, RecordedAt: t0}, s.journal[0])
	require.Len(t, s.keyRequests, 1)
	assert.Equal(t, adminport.DestroyTenantKeysRequest{TenantID: s.request.TenantID, DestroyedBy: adminport.KeyDestroyerSystem,
		DestroyedByID: datareq.SagaActor, Reason: adminport.KeyReasonOrganizationDeletion, DataRequestID: s.request.RequestID},
		s.keyRequests[0])
	assert.Equal(t, tenantport.DeletionStepDone, s.statusOf("tenant_keys").Status)

	// Журнал не настроен: шаг отказывает, ключ цел.
	s2 := newSaga(t)
	s2.request.Steps = []tenantport.DeletionStep{{Owner: "devices", Status: tenantport.DeletionStepDone, Attempts: 1,
		CompletedAt: new(t0.Add(-time.Hour))}}
	s2.owners.Journal = nil
	_, err = s2.deleter().Delete(t.Context(), s2.args(), fence(t), false)
	require.ErrorIs(t, err, datareq.ErrNoKeyJournal)
	assert.Empty(t, s2.keyRequests)
	assert.Contains(t, s2.statusOf("tenant_keys").FailureReason, "журнал уничтожений")
}

// FR-48a, US-106 (R1.5.5): заявка субъекта на уничтожение — свои шаги:
// учётная запись и профиль, каналы, архивы выгрузок субъекта, затем
// ожидание истечения копий адреса вне таблиц (7 суток с часом от подачи);
// данные организации не затрагиваются; заявка COMPLETED после ожидания.
func TestDelete_SubjectSteps(t *testing.T) {
	t.Parallel()
	s := newSaga(t)
	user := uuid.New()
	s.request.SubjectUserID = user
	d := s.deleter()
	_, err := d.Delete(t.Context(), s.args(), fence(t), false)
	after, wait := datareq.NotReady(err)
	require.True(t, wait, "%v", err)
	assert.Equal(t, datareq.SubjectCopiesRetention, after)
	assert.Equal(t, []string{"subject:identity:" + user.String(), "subject:notifications:" + user.String(),
		"subject:exports:" + datareq.SubjectPrefix(s.request.TenantID, user)}, s.calls, "только данные субъекта")
	assert.Equal(t, []string{"identity", "notifications", "exports", "copies"}, owners(s.request.Steps))
	assert.Equal(t, tenantport.DeletionStepPending, s.statusOf("copies").Status)

	s.clock.Advance(datareq.SubjectCopiesRetention)
	_, err = d.Delete(t.Context(), s.args(), fence(t), false)
	require.NoError(t, err)
	assert.Equal(t, tenantport.DataRequestCompleted, s.request.Status)
	assert.Len(t, s.calls, 3, "выполненные шаги не повторяются")
	assert.Equal(t, 7*24*time.Hour+time.Hour, datareq.SubjectCopiesRetention)
	assert.Less(t, cleanup.OutboxRetention, datareq.SubjectCopiesRetention, "дольше очистки исходящих таблиц")
}

func owners(steps []tenantport.DeletionStep) []string {
	out := make([]string, 0, len(steps))
	for _, st := range steps {
		out = append(out, st.Owner)
	}
	return out
}
