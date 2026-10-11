// Package support — операции консоли поддержки (EPIC-7, R1.4): сценарии
// сотрудника платформы над организациями и устройствами любых
// организаций.
//
// На R0–R1 консоль — часть Gateway, а не отдельный контейнер Platform
// Admin & Audit (C4 L4 10j): прикладные модули вызываются через свои
// порты, а журнал аудита пишет точка входа консоли напрямую
// (06-data-contracts.md, раздел 4.2; admin.proto, RecordAdminAction).
// Компоненты 10j отображаются так: Access Guard (02) — staff.Middleware и
// тип Operator; Data Minimization Filter (03) — тип OrganizationSummary;
// Tenant и Device Operations Proxy (04, 05) — методы Console.
package support

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	adminport "alveola/internal/admin/port"
	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	tenantport "alveola/internal/tenant/port"
)

// Operator — сотрудник платформы, выполняющий операцию консоли (10j/02,
// Operator). Отдельный тип, а не идентификатор пользователя организации:
// оператор действует НАД организациями, контекста организации у него нет
// (noTenantScope), и подставить его туда, где ожидается пользователь
// организации, компилятор не даст.
type Operator struct {
	id string
}

// ID — идентификатор сотрудника: sub учётной записи области
// alveola-platform (Actor PLATFORM_OPERATOR журнала аудита).
func (o Operator) ID() string { return o.id }

// errNotOperator — в контексте нет сотрудника поддержки.
var errNotOperator = errors.New("support: запрос не от сотрудника поддержки")

// OperatorFrom — оператор из субъекта запроса. Субъект — сотрудник
// области alveola-platform с ролью platform:support; проверки входа,
// второго фактора и роли выполняет staff.Middleware ДО обработчика, а
// здесь тип не создаётся без них: обработчик, по ошибке зарегистрированный
// без staff.Middleware, получит 401, а не выполнит операцию от имени
// никого.
func OperatorFrom(ctx context.Context) (Operator, error) {
	p, ok := authn.FromContext(ctx)
	if !ok || !p.HasPlatformRole(authn.PlatformSupport) || strings.TrimSpace(p.Subject) == "" {
		return Operator{}, apperr.Wrap(apperr.Unauthenticated, errNotOperator)
	}
	return Operator{id: p.Subject}, nil
}

// OrganizationSummary — ВЕСЬ допустимый объём сведений об организации для
// сотрудника поддержки (FR-32, BR-25; 10j/03, Summary): идентификатор,
// название, тариф, статус и агрегированные счётчики. Полей для показаний,
// участников, адресов, площадок и правил в типе нет — их нельзя вернуть
// по ошибке: новое поле требует изменения типа, видимого на ревью.
//
// LimitsOverridden — признак индивидуального расширения пределов: без
// него оператор видит «12 устройств при пределе 10» и не отличает
// нарушение от согласованного расширения; само расширение не
// показывается.
type OrganizationSummary struct {
	ID               uuid.UUID
	Name             string
	Plan             tenantport.Plan
	Status           tenantport.Status
	DeviceCount      int32
	UserCount        int32
	LimitsOverridden bool
	CreatedAt        time.Time
}

// OrganizationFilter — отбор перечня организаций.
type OrganizationFilter struct {
	Statuses []tenantport.Status
	Query    string
	Cursor   string
	Limit    int32
}

// countWorkers — одновременных запросов счётчиков страницы: отчёт об
// использовании собирается на организацию (устройства — модулем
// устройств, участники — своим), а страница — до 200 организаций.
const countWorkers = 8

// Deps — порты модулей, которые нужны консоли.
type Deps struct {
	// Tenants — реестр организаций: перечень (ListTenants) и отчёт об
	// использовании (GetUsageReport) для счётчиков.
	Tenants tenantport.Tenant
	// Audit — журнал операторов модуля admin (R1.4.2): каждое чтение
	// клиентских данных и каждое действие сотрудника записываются ДО
	// выдачи данных и до выполнения действия.
	Audit adminport.PlatformAdmin
	// Devices — реестр устройств: поиск по серийному номеру и перевыпуск
	// кода привязки (R1.4.4).
	Devices deviceport.DeviceRegistry
	// Runtime — последний признак живости устройства (R1.4.4); nil — без
	// него.
	Runtime runtimeport.DeviceRuntime
	// TenantCache — кэш состояния организаций Gateway (tenantctx.Binder,
	// R1.4.3): блокировка и её снятие сбрасывают его на этой реплике;
	// nil — сбрасывать нечего.
	TenantCache TenantCache
	// Logger — журнал процесса: отказ записи отклонённой попытки
	// (RecordRefusal) ответ не меняет.
	Logger *slog.Logger
}

// TenantCache — кэш состояния организаций (tenantctx.Binder).
type TenantCache interface {
	Invalidate(tenantID uuid.UUID)
}

// Console — операции консоли поддержки.
type Console struct {
	tenants tenantport.Tenant
	audit   adminport.PlatformAdmin
	devices deviceport.DeviceRegistry
	runtime runtimeport.DeviceRuntime
	cache   TenantCache
	logger  *slog.Logger
}

// New собирает консоль.
func New(d Deps) *Console {
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Console{tenants: d.Tenants, audit: d.Audit, devices: d.Devices, runtime: d.Runtime, cache: d.TenantCache,
		logger: logger}
}

// actor — субъект записи журнала: сотрудник платформы.
func (o Operator) actor() adminport.Actor {
	return adminport.Actor{Type: adminport.ActorPlatformOperator, ID: o.id}
}

// Объекты записей журнала (target_type).
const (
	TargetOrganization = "organization"
	TargetDevice       = "device"
	TargetAuditLog     = "audit_log"
	TargetPlatform     = "platform"
)

// viewed записывает чтение клиентских данных (CLIENT_DATA_VIEWED, FR-35,
// US-706) по каждой организации tenants: запись — на организацию, чьи
// данные показаны, с её названием на момент чтения (шифротекстом её
// ключа). Записи — параллельно, не больше countWorkers сразу; отказ любой
// записи — отказ чтения: данные без свидетельства не выдаются.
func (c *Console) viewed(ctx context.Context, op Operator, targetType string, ids []uuid.UUID) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(countWorkers)
	for _, id := range ids {
		g.Go(func() error {
			_, err := c.audit.RecordAdminAction(gctx, adminport.RecordAdminActionRequest{
				TenantID: id, Actor: op.actor(), Action: adminport.ActionClientDataViewed,
				TargetType: targetType, TargetID: id.String(), ReasonCode: adminport.ReasonSupportRequest,
				Outcome: adminport.OutcomeSucceeded,
			})
			return err
		})
	}
	return g.Wait()
}

// ListOrganizations — перечень организаций со статусом, тарифом и
// счётчиками (FR-32, US-701). Счётчики — из отчёта об использовании
// модуля организаций (устройства считает их владелец, участники — Tenant
// Management; решение Р-11); запросы по организациям страницы идут
// параллельно, но не больше countWorkers сразу. Отказ отчёта любой
// организации — отказ перечня: перечень с пропущенными счётчиками выглядел
// бы как организация без устройств. Перед выдачей каждая организация
// страницы получает запись чтения в журнале аудита (R1.4.2, viewed).
func (c *Console) ListOrganizations(ctx context.Context, op Operator, f OrganizationFilter) ([]OrganizationSummary, string, error) {
	resp, err := c.tenants.ListTenants(ctx, tenantport.ListTenantsRequest{
		SupportOperatorID: op.ID(), Statuses: f.Statuses, Query: f.Query, Cursor: f.Cursor, Limit: f.Limit,
	})
	if err != nil {
		return nil, "", err
	}
	out := make([]OrganizationSummary, len(resp.Result.Tenants))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(countWorkers)
	for i, t := range resp.Result.Tenants {
		g.Go(func() (err error) {
			out[i], err = c.summary(gctx, t)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, "", err
	}
	ids := make([]uuid.UUID, 0, len(out))
	for _, o := range out {
		ids = append(ids, o.ID)
	}
	if err := c.viewed(ctx, op, TargetOrganization, ids); err != nil {
		return nil, "", err
	}
	return out, resp.Result.NextCursor, nil
}

// summary — сводка организации t со счётчиками из её отчёта об
// использовании.
func (c *Console) summary(ctx context.Context, t tenantport.TenantInfo) (OrganizationSummary, error) {
	u, err := c.tenants.GetUsageReport(ctx, tenantport.GetUsageReportRequest{TenantID: t.TenantID})
	if err != nil {
		return OrganizationSummary{}, err
	}
	return OrganizationSummary{
		ID: t.TenantID, Name: t.Name, Plan: t.Plan, Status: t.Status, CreatedAt: t.CreatedAt,
		DeviceCount: u.Usage.Devices.Current, UserCount: u.Usage.Users.Current,
		LimitsOverridden: u.Usage.Devices.Overridden || u.Usage.Users.Overridden || u.Usage.Sites.Overridden,
	}, nil
}

// AuditFilter — отбор журнала операторов в консоли.
type AuditFilter struct {
	// TenantID — организация; uuid.Nil — все.
	TenantID uuid.UUID
	// OperatorID — сотрудник; пусто — все.
	OperatorID string
	From, To   time.Time
	Cursor     string
	Limit      int32
}

// ListAuditLog — журнал административных действий (FR-35, NFR-AUD-1;
// QueryAdminLog ролью alveola_audit_reader, И-9): новые записи первыми,
// название организации — расшифрованное. Само чтение журнала — тоже
// чтение клиентских данных (в записях — названия организаций): оно
// записывается в журнал до выдачи как действие уровня платформы с
// объектом audit_log и организацией отбора в target_id — организация
// отбора могла быть удалена (журнал её переживает), и снимка её названия
// уже не сделать.
func (c *Console) ListAuditLog(ctx context.Context, op Operator, f AuditFilter) ([]adminport.AdminLogEntry, string, error) {
	resp, err := c.audit.QueryAdminLog(ctx, adminport.QueryAdminLogRequest{
		TenantID: f.TenantID, ActorID: f.OperatorID,
		Range: adminport.TimeRange{From: f.From, To: f.To},
		Page:  adminport.PageRequest{Cursor: f.Cursor, Limit: f.Limit},
	})
	if err != nil {
		return nil, "", err
	}
	target := "*"
	if f.TenantID != uuid.Nil {
		target = f.TenantID.String()
	}
	if _, err := c.audit.RecordAdminAction(ctx, adminport.RecordAdminActionRequest{
		Actor: op.actor(), Action: adminport.ActionClientDataViewed, TargetType: TargetAuditLog, TargetID: target,
		ReasonCode: adminport.ReasonSupportRequest, Outcome: adminport.OutcomeSucceeded,
	}); err != nil {
		return nil, "", err
	}
	return resp.Entries, resp.Page.NextCursor, nil
}

// refusalActions — действие журнала по маршруту операции консоли:
// отклонённая попытка записывается тем действием, которое сотрудник
// пытался выполнить.
var refusalActions = map[string]adminport.AdminAction{
	"GET /api/v1/support/organizations":                        adminport.ActionClientDataViewed,
	"POST /api/v1/support/organizations/{orgId}/block":         adminport.ActionTenantBlocked,
	"POST /api/v1/support/organizations/{orgId}/unblock":       adminport.ActionTenantUnblocked,
	"PUT /api/v1/support/organizations/{orgId}/limit-override": adminport.ActionLimitOverrideSet,
	"GET /api/v1/support/devices":                              adminport.ActionClientDataViewed,
	"POST /api/v1/support/devices/{deviceId}/force-rebind":     adminport.ActionDeviceForceRebound,
	"POST /api/v1/support/devices/{deviceId}/reset-claim-code": adminport.ActionClaimCodeReset,
	"GET /api/v1/support/audit-log":                            adminport.ActionClientDataViewed,
}

// refusalTimeout — срок записи отклонённой попытки: ответ уже отправлен,
// и запись не должна держать горутину запроса дольше.
const refusalTimeout = 5 * time.Second

// RecordRefusal — запись отклонённой попытки сотрудника (10j/02, checks:
// «каждая проверка при отказе пишет в журнал аудита с указанием
// причины»; 10j/06, rejectedRule): сотрудник области alveola-platform без
// второго фактора (401 — MFA_REQUIRED) либо без роли platform:support
// (403 — PERMISSION_DENIED). Вызывает staff.Middleware (WithRefusals)
// после ответа; запрос без субъекта (нет токена, токен области клиентов)
// не записывается — «кто» неизвестен, а журнал запросов без токена
// превращался бы в журнал сканирования портов. Запись — уровня платформы:
// объект попытки — идентификатор из пути (организация, устройство), но
// снимок названия организации ради отказа не делается. Отказ записи — в
// журнал процесса: ответ уже отправлен.
func (c *Console) RecordRefusal(r *http.Request, status int) {
	action, ok := refusalActions[r.Pattern]
	if !ok {
		return
	}
	p, ok := authn.FromContext(r.Context())
	if !ok || p.Realm != authn.RealmPlatform || strings.TrimSpace(p.Subject) == "" {
		return
	}
	reason := adminport.ReasonMFARequired
	if status == http.StatusForbidden {
		reason = adminport.ReasonPermissionDenied
	}
	targetType, targetID := TargetPlatform, "*"
	if id := r.PathValue("orgId"); id != "" {
		targetType, targetID = TargetOrganization, id
	} else if id := r.PathValue("deviceId"); id != "" {
		targetType, targetID = TargetDevice, id
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), refusalTimeout)
	defer cancel()
	_, err := c.audit.RecordAdminAction(ctx, adminport.RecordAdminActionRequest{
		Actor: adminport.Actor{Type: adminport.ActorPlatformOperator, ID: p.Subject}, Action: action,
		TargetType: targetType, TargetID: targetID, ReasonCode: reason, Outcome: adminport.OutcomeFailed,
	})
	if err != nil {
		c.logger.ErrorContext(ctx, "support: отклонённая попытка не записана в журнал аудита",
			"operation", r.Pattern, "status", status, "err", err)
	}
}
