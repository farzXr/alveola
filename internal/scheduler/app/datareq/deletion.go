package datareq

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	adminport "alveola/internal/admin/port"
	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
	identityport "alveola/internal/identity/port"
	monitoringport "alveola/internal/monitoring/port"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/clock"
	"alveola/internal/scheduler/app/lease"
	"alveola/internal/scheduler/domain"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// DeleteArgs — задание удаления данных организации по заявке (FR-47).
type DeleteArgs struct {
	RequestID uuid.UUID `json:"request_id"`
	TenantID  uuid.UUID `json:"tenant_id"`
}

// Kind — тип задания river.
func (DeleteArgs) Kind() string { return "scheduler.data_deletion" }

// DeleteMaxAttempts — попыток задания удаления. Отсрочка river растёт как
// четвёртая степень номера попытки: 25 попыток — около трёх недель
// повторов, в пределах 30-дневного срока (NFR-COMPL-1). Ожидание условия
// (ErrNotReady) попыткой не считается.
const DeleteMaxAttempts = 25

// QuietPeriod — тишина после отвязки устройств перед удалением
// показаний по умолчанию (datalifecycle.quiet_period): показание,
// принятое до отвязки, доходит до ClickHouse через шину за секунды, кэш
// разрешения устройства живёт до минуты (R0.6.3). Удаление показаний
// раньше оставило бы опоздавшие строки.
const QuietPeriod = 2 * time.Minute

// Шаги саги — владельцы данных (DeletionStep.owner) в порядке исполнения.
const (
	StepDevices        = "devices"
	StepDeviceCommands = "device_commands"
	StepTelemetry      = "telemetry"
	StepMonitoring     = "monitoring"
	StepNotifications  = "notifications"
	StepSites          = "sites"
	StepAuthz          = "authz"
	StepOrganization   = "organization"
	StepIdentity       = "identity"
	StepExports        = "exports"
	StepOutbox         = "outbox"
	// StepTenantKeys — уничтожение ключей организации с записью в журнал
	// аудита (FR-47a, R1.5.4): последним — после него шифротексты
	// организации нечитаемы, и повторять шаги, которым они нужны, нельзя.
	StepTenantKeys = "tenant_keys"
	// StepCopies — заявка субъекта (R1.5.5): ожидание срока хранения
	// копий адреса вне колонок (SubjectCopiesRetention).
	StepCopies = "copies"
)

// ErrNotReady — условие шага ещё не выполнено (тишина приёма показаний,
// неопубликованные события организации): задание повторяется через
// After, попытка не тратится.
type ErrNotReady struct {
	Step  string
	After time.Duration
}

func (e *ErrNotReady) Error() string {
	return fmt.Sprintf("шаг %s ждёт условия, повтор через %s", e.Step, e.After)
}

// NotReady — ошибка ожидания условия и через сколько повторить.
func NotReady(err error) (time.Duration, bool) {
	var nr *ErrNotReady
	if errors.As(err, &nr) {
		return nr.After, true
	}
	return 0, false
}

// RelationsPurger — отношения организации в движке авторизации
// (adapter/authzpurge); nil — движок встроенный, отношений вне таблиц
// нет.
type RelationsPurger interface {
	PurgeTenant(ctx context.Context, tenantID uuid.UUID) (int, error)
}

// OutboxEraser — опубликованные записи исходящих таблиц, не взятые
// публикатором записи отношений и неразобранные сообщения организации
// (adapter/repo.OutboxEraser); pending — оставшиеся неопубликованные.
type OutboxEraser interface {
	PurgeTenant(ctx context.Context, tenantID uuid.UUID) (deleted, pending int64, err error)
}

// Owners — владельцы данных, которых обходит сага удаления (10k/07,
// Purger: «реализуют владельцы данных»).
type Owners struct {
	Tenants       tenantport.Tenant
	Devices       deviceport.DeviceRegistry
	Runtime       runtimeport.DeviceRuntime
	Telemetry     aggregationport.TelemetryAggregation
	Rules         monitoringport.MonitoringRules
	Notifications notificationport.Notifications
	Identity      identityport.Identity
	// Relations — nil при встроенном движке авторизации (шаг SKIPPED).
	Relations RelationsPurger
	// Archives — nil без хранилища архивов (шаг SKIPPED).
	Archives Archives
	Outbox   OutboxEraser
	// Keys — уничтожение ключей организации (модуль admin, R1.5.4).
	Keys adminport.KeyDestruction
	// Journal — журнал уничтожений вне базы; nil — не настроен (шаг
	// tenant_keys отказывает, ErrNoKeyJournal).
	Journal KeyJournal
}

// step — шаг саги: владелец и действие. skipped — шаг неприменим.
type step struct {
	owner string
	run   func(ctx context.Context, r tenantport.DataRequestInfo, done map[string]tenantport.DeletionStep) (skipped bool, err error)
}

// Deleter — исполнитель саги удаления данных организации (10k/07).
//
// Сага, а не транзакция: шаги идут в разных схемах и во внешних системах
// (ClickHouse, Permify, Keycloak, объектное хранилище), общей транзакции
// нет. Поэтому состояние каждого шага хранится в заявке (владелец записи —
// Tenant Management, FR-48), каждый шаг идемпотентен, компенсаций нет —
// отказ означает повтор, а не откат; заявка переходит в COMPLETED, только
// когда подтверждены ВСЕ шаги (allOrNothingRule).
//
// Порядок — обратный зависимостям (10k/07, deletionOrder), с одним
// отступлением: устройства отвязываются ПЕРВЫМИ. Только отвязка
// прекращает поступление показаний; удалив показания раньше, сага
// оставила бы строки, принятые между шагами. Показания удаляются после
// тишины quiet.
type Deleter struct {
	owners Owners
	steps  []step
	// subjectSteps — шаги заявки субъекта на уничтожение его данных
	// (FR-48a, R1.5.5).
	subjectSteps []step
	quiet        time.Duration
	clock        clock.Clock
	logger       *slog.Logger
}

// NewDeleter собирает сагу; quiet — тишина приёма показаний после
// отвязки устройств (datalifecycle.quiet_period), 0 — QuietPeriod.
func NewDeleter(o Owners, quiet time.Duration, clk clock.Clock, logger *slog.Logger) *Deleter {
	if logger == nil {
		logger = slog.Default()
	}
	if quiet <= 0 {
		quiet = QuietPeriod
	}
	d := &Deleter{owners: o, quiet: quiet, clock: clk, logger: logger}
	d.steps = []step{
		{StepDevices, d.devices},
		{StepDeviceCommands, d.deviceCommands},
		{StepTelemetry, d.telemetry},
		{StepMonitoring, d.monitoring},
		{StepNotifications, d.notifications},
		{StepSites, d.part(tenantport.PurgeSites)},
		{StepAuthz, d.authz},
		{StepOrganization, d.part(tenantport.PurgeOrganization)},
		{StepIdentity, d.identity},
		{StepExports, d.exports},
		{StepOutbox, d.outbox},
		{StepTenantKeys, d.tenantKeys},
	}
	d.subjectSteps = []step{
		{StepIdentity, d.subjectIdentity},
		{StepNotifications, d.subjectNotifications},
		{StepExports, d.subjectExports},
		{StepCopies, d.subjectCopies},
	}
	return d
}

// Steps — владельцы шагов в порядке исполнения.
func (d *Deleter) Steps() []string {
	out := make([]string, 0, len(d.steps))
	for _, s := range d.steps {
		out = append(out, s.owner)
	}
	return out
}

// Delete исполняет заявку на удаление: шаги по порядку, пропуская
// выполненные; после каждого — состояние шагов в заявке. last —
// последняя попытка задания: её отказ переводит шаг и заявку в FAILED
// (13-runbook.md, 4.34: устранить причину, возобновить `alveola data
// retry`). Ожидание условия — ErrNotReady (исполнитель задания
// откладывает его, не тратя попытки).
func (d *Deleter) Delete(ctx context.Context, args DeleteArgs, f lease.Fence, last bool) (domain.Stats, error) {
	t := d.owners.Tenants
	got, err := t.GetDataRequest(ctx, tenantport.GetDataRequestRequest{RequestID: args.RequestID, TenantID: args.TenantID})
	if err != nil {
		return domain.Stats{}, fmt.Errorf("удаление %s: заявка: %w", args.RequestID, err)
	}
	r := got.Request
	if r.Kind != tenantport.DataRequestDeletion || r.Status.Terminal() {
		return domain.Stats{}, nil
	}
	steps := d.steps
	if r.SubjectUserID != uuid.Nil {
		steps = d.subjectSteps
	}
	state := initial(steps, r.Steps)
	if err := d.save(ctx, r, tenantport.DataRequestInProgress, state, ""); err != nil {
		return domain.Stats{}, err
	}
	var stats domain.Stats
	for i, s := range steps {
		if st := state[i].Status; st == tenantport.DeletionStepDone || st == tenantport.DeletionStepSkipped {
			continue
		}
		// Ограждение (10k/02): шаги пишут во внешние системы — прогон,
		// вытесненный новым, останавливается до шага.
		if err := f.Check(ctx); err != nil {
			return stats, err
		}
		skipped, err := s.run(ctx, r, byOwner(state))
		if _, wait := NotReady(err); wait {
			return stats, err
		}
		now := d.clock.Now().UTC()
		if err != nil {
			state[i].Attempts++
			state[i].FailureReason = failureReason(err)
			status, reason := tenantport.DataRequestInProgress, ""
			if last {
				state[i].Status = tenantport.DeletionStepFailed
				status, reason = tenantport.DataRequestFailed, "шаг "+s.owner+": "+failureReason(err)
			}
			if serr := d.save(ctx, r, status, state, reason); serr != nil {
				return stats, errors.Join(err, serr)
			}
			d.logger.ErrorContext(ctx, "шаг удаления данных не выполнен", "request_id", r.RequestID,
				"tenant_id", r.TenantID, "subject", r.SubjectUserID, "step", s.owner, "attempt", state[i].Attempts, "err", err)
			if last {
				return stats, nil
			}
			return stats, fmt.Errorf("удаление %s: шаг %s: %w", r.RequestID, s.owner, err)
		}
		state[i].Status, state[i].CompletedAt, state[i].FailureReason = tenantport.DeletionStepDone, &now, ""
		if skipped {
			state[i].Status = tenantport.DeletionStepSkipped
		}
		state[i].Attempts++
		stats.Items++
		if err := d.save(ctx, r, tenantport.DataRequestInProgress, state, ""); err != nil {
			return stats, err
		}
	}
	if err := d.save(ctx, r, tenantport.DataRequestCompleted, state, ""); err != nil {
		return stats, err
	}
	d.logger.InfoContext(ctx, "данные удалены", "request_id", r.RequestID, "tenant_id", r.TenantID,
		"subject", r.SubjectUserID)
	return stats, nil
}

// initial — состояние шагов: сохранённое для известных владельцев, иначе
// PENDING. Состав шагов задаёт исполнитель: шаг, добавленный новой
// версией, войдёт в незавершённую заявку ожидающим.
func initial(steps []step, saved []tenantport.DeletionStep) []tenantport.DeletionStep {
	prev := byOwner(saved)
	out := make([]tenantport.DeletionStep, 0, len(steps))
	for _, s := range steps {
		st, ok := prev[s.owner]
		if !ok {
			st = tenantport.DeletionStep{Owner: s.owner, Status: tenantport.DeletionStepPending}
		}
		if st.Status == tenantport.DeletionStepFailed {
			// Возобновлённая заявка (alveola data retry): шаг повторяется.
			st.Status = tenantport.DeletionStepPending
		}
		out = append(out, st)
	}
	return out
}

func byOwner(steps []tenantport.DeletionStep) map[string]tenantport.DeletionStep {
	out := make(map[string]tenantport.DeletionStep, len(steps))
	for _, s := range steps {
		out[s.Owner] = s
	}
	return out
}

// save — состояние шагов и заявки у владельца записи.
func (d *Deleter) save(ctx context.Context, r tenantport.DataRequestInfo, status tenantport.DataRequestStatus,
	steps []tenantport.DeletionStep, reason string) error {
	_, err := d.owners.Tenants.UpdateDataRequestStatus(ctx, tenantport.UpdateDataRequestStatusRequest{
		TenantID: r.TenantID, RequestID: r.RequestID, Status: status, Steps: steps, FailureReason: reason,
	})
	if err != nil {
		return fmt.Errorf("заявка %s → %s: %w", r.RequestID, status, err)
	}
	return nil
}

func (d *Deleter) devices(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	_, err := d.owners.Devices.PurgeTenantData(ctx, deviceport.PurgeTenantDataRequest{TenantID: r.TenantID, DataRequestID: r.RequestID})
	return false, err
}

func (d *Deleter) deviceCommands(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	_, err := d.owners.Runtime.PurgeTenantData(ctx, runtimeport.PurgeTenantDataRequest{TenantID: r.TenantID, DataRequestID: r.RequestID})
	return false, err
}

// telemetry — показания и агрегаты; не раньше тишины quiet после
// отвязки устройств.
func (d *Deleter) telemetry(ctx context.Context, r tenantport.DataRequestInfo, done map[string]tenantport.DeletionStep) (bool, error) {
	if dev := done[StepDevices]; dev.CompletedAt != nil {
		if wait := dev.CompletedAt.Add(d.quiet).Sub(d.clock.Now()); wait > 0 {
			return false, &ErrNotReady{Step: StepTelemetry, After: wait}
		}
	}
	_, err := d.owners.Telemetry.PurgeTenantData(ctx, aggregationport.PurgeTenantDataRequest{TenantID: r.TenantID, DataRequestID: r.RequestID})
	return false, err
}

func (d *Deleter) monitoring(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	_, err := d.owners.Rules.PurgeTenantData(ctx, monitoringport.PurgeTenantDataRequest{TenantID: r.TenantID, DataRequestID: r.RequestID})
	return false, err
}

func (d *Deleter) notifications(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	_, err := d.owners.Notifications.PurgeTenantData(ctx, notificationport.PurgeTenantDataRequest{TenantID: r.TenantID,
		DataRequestID: r.RequestID})
	return false, err
}

func (d *Deleter) part(p tenantport.PurgePart) func(context.Context, tenantport.DataRequestInfo, map[string]tenantport.DeletionStep) (bool, error) {
	return func(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
		_, err := d.owners.Tenants.PurgeTenantData(ctx, tenantport.PurgeTenantDataRequest{TenantID: r.TenantID,
			DataRequestID: r.RequestID, Part: p})
		return false, err
	}
}

func (d *Deleter) authz(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	if d.owners.Relations == nil {
		return true, nil
	}
	_, err := d.owners.Relations.PurgeTenant(ctx, r.TenantID)
	return false, err
}

func (d *Deleter) identity(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	_, err := d.owners.Identity.DeleteByTenant(ctx, identityport.DeleteByTenantRequest{TenantID: r.TenantID, DataRequestID: r.RequestID})
	return false, err
}

func (d *Deleter) exports(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	if d.owners.Archives == nil {
		return true, nil
	}
	_, err := d.owners.Archives.RemovePrefix(ctx, TenantPrefix(r.TenantID))
	return false, err
}

// outbox — опубликованные записи исходящих таблиц организации и её не
// взятые публикатором записи отношений; пока у организации есть
// неопубликованные доменные события (событие отвязки устройства ещё не
// дошло до отзыва сертификата), шаг ждёт.
func (d *Deleter) outbox(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	_, pending, err := d.owners.Outbox.PurgeTenant(ctx, r.TenantID)
	if err != nil {
		return false, err
	}
	if pending > 0 {
		return false, &ErrNotReady{Step: StepOutbox, After: 30 * time.Second}
	}
	// Запись отношения, опубликованная между шагом authz и этим шагом,
	// вернула бы кортеж организации в движок: очередь пуста — повторная
	// очистка движка окончательна.
	if d.owners.Relations != nil {
		if _, err := d.owners.Relations.PurgeTenant(ctx, r.TenantID); err != nil {
			return false, err
		}
	}
	return false, nil
}

// tenantKeys — ключи организации: сначала запись в журнал уничтожений вне
// базы, затем уничтожение с записью в журнал аудита (одна транзакция,
// модуль admin). Порядок обратный был бы опасен: уничтоженный ключ без
// записи в журнале вернулся бы с восстановленной копией базы. Повтор
// после отказа перезаписывает запись журнала, а уничтожение уже
// уничтоженных ключей — пустой ответ без новой записи аудита.
func (d *Deleter) tenantKeys(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	if d.owners.Journal == nil {
		return false, ErrNoKeyJournal
	}
	if err := d.owners.Journal.Record(ctx, KeyDestruction{TenantID: r.TenantID, RequestID: r.RequestID,
		RequestedAt: r.RequestedAt.UTC(), RecordedAt: d.clock.Now().UTC()}); err != nil {
		return false, fmt.Errorf("журнал уничтожений ключей: %w", err)
	}
	_, err := d.owners.Keys.DestroyTenantKeys(ctx, adminport.DestroyTenantKeysRequest{
		TenantID: r.TenantID, DestroyedBy: adminport.KeyDestroyerSystem, DestroyedByID: SagaActor,
		Reason: adminport.KeyReasonOrganizationDeletion, DataRequestID: r.RequestID,
	})
	return false, err
}

// SubjectCopiesRetention — сколько живут копии адреса субъекта вне
// колонок, которые шаги не удаляют (сверка R0.10.6, G6-04): тело события
// notifications.requested в tenants.outbox — до очистки опубликованных
// записей (cleanup.OutboxRetention, 7 суток), тело события в журнале
// доставок внутренней шины platform.bus_deliveries — до очистки
// завершённых доставок (inproc.Options.Retention, 7 суток), тело ответа
// POST …/invitations в кэше идемпотентности Redis — 24 часа (idem.ResultTTL).
// Заявка субъекта завершается не раньше, чем истекут все: уничтожение
// подтверждается только тогда, когда копий не осталось, — в пределах
// законных 30 дней.
const SubjectCopiesRetention = 7*24*time.Hour + time.Hour

// subjectIdentity — учётная запись субъекта удаляется, профиль
// обезличивается (FR-48a).
func (d *Deleter) subjectIdentity(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	_, err := d.owners.Identity.DeleteUser(ctx, identityport.DeleteUserRequest{TenantID: r.TenantID, UserID: r.SubjectUserID,
		DataRequestID: r.RequestID})
	return false, err
}

// subjectNotifications — контактные каналы субъекта отозваны, адреса
// стёрты.
func (d *Deleter) subjectNotifications(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	_, err := d.owners.Notifications.PurgeUserData(ctx, notificationport.PurgeUserDataRequest{TenantID: r.TenantID,
		UserID: r.SubjectUserID, DataRequestID: r.RequestID})
	return false, err
}

// subjectExports — архивы выгрузок субъекта; без хранилища — SKIPPED.
func (d *Deleter) subjectExports(ctx context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	if d.owners.Archives == nil {
		return true, nil
	}
	_, err := d.owners.Archives.RemovePrefix(ctx, SubjectPrefix(r.TenantID, r.SubjectUserID))
	return false, err
}

// subjectCopies — ожидание истечения копий адреса вне колонок.
func (d *Deleter) subjectCopies(_ context.Context, r tenantport.DataRequestInfo, _ map[string]tenantport.DeletionStep) (bool, error) {
	if wait := r.RequestedAt.Add(SubjectCopiesRetention).Sub(d.clock.Now()); wait > 0 {
		return false, &ErrNotReady{Step: StepCopies, After: wait}
	}
	return false, nil
}
