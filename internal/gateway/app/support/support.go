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
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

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
}

// Console — операции консоли поддержки.
type Console struct {
	tenants tenantport.Tenant
}

// New собирает консоль.
func New(d Deps) *Console {
	return &Console{tenants: d.Tenants}
}

// ListOrganizations — перечень организаций со статусом, тарифом и
// счётчиками (FR-32, US-701). Счётчики — из отчёта об использовании
// модуля организаций (устройства считает их владелец, участники — Tenant
// Management; решение Р-11); запросы по организациям страницы идут
// параллельно, но не больше countWorkers сразу. Отказ отчёта любой
// организации — отказ перечня: перечень с пропущенными счётчиками выглядел
// бы как организация без устройств.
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
		out[i] = OrganizationSummary{ID: t.TenantID, Name: t.Name, Plan: t.Plan, Status: t.Status, CreatedAt: t.CreatedAt}
		g.Go(func() error {
			u, err := c.tenants.GetUsageReport(gctx, tenantport.GetUsageReportRequest{TenantID: t.TenantID})
			if err != nil {
				return err
			}
			out[i].DeviceCount = u.Usage.Devices.Current
			out[i].UserCount = u.Usage.Users.Current
			out[i].LimitsOverridden = u.Usage.Devices.Overridden || u.Usage.Users.Overridden || u.Usage.Sites.Overridden
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, "", err
	}
	return out, resp.Result.NextCursor, nil
}
