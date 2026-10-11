// Package quota — пределы тарифа организации (C4 L4
// 10e/07-quota-service.puml). Сервис отдаёт ПРЕДЕЛ (GetPlanLimits), а
// занятое считает владелец объектов (решение Р-11): правила — Monitoring
// & Rules, устройства — Device Identity. Пользователи и площадки — в
// схеме tenants, и их пределы проверяет этот сервис (CheckUser — R0.4.11,
// CheckSite — R1.3.5) общим механизмом check.
package quota

import (
	"context"
	"fmt"
	"hash/fnv"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/app/tenants"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// TenantReader — чтение организации контекста транзакции (исходящий
// порт; реализация — internal/tenant/adapter/repo).
type TenantReader interface {
	Current(ctx context.Context, tx pgx.Tx) (domain.Tenant, error)
}

// Counter — занятое по ресурсам схемы tenants в организации контекста
// транзакции (исходящий порт; реализация —
// internal/tenant/adapter/repo.MemberRepo). Подсчёт площадок добавит
// R1.3.5 вместе с таблицей tenants.sites.
type Counter interface {
	// CountUsers — активные участники и действующие (не истёкшие к now)
	// приглашения.
	CountUsers(ctx context.Context, tx pgx.Tx, now time.Time) (members, pending int, err error)
}

// Service — пределы тарифа.
type Service struct {
	pool    *pg.Pool
	repo    TenantReader
	counter Counter
	plans   domain.PlanCatalog
	clock   clock.Clock
}

// New возвращает сервис с тарифной таблицей plans. Часы — зависимость, а
// не деталь: сравнение срока расширения с текущим моментом — часть
// решения, и тест обязан временем управлять (10e/07, overrideExpiryRule).
func New(pool *pg.Pool, repo TenantReader, counter Counter, plans domain.PlanCatalog, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, counter: counter, plans: plans, clock: clk}
}

// GetPlanLimits возвращает эффективные пределы организации req.TenantID.
func (s *Service) GetPlanLimits(ctx context.Context, req port.GetPlanLimitsRequest) (port.GetPlanLimitsResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetPlanLimitsResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
		})
	}
	var t domain.Tenant
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		t, err = s.repo.Current(ctx, tx)
		return err
	})
	if err != nil {
		return port.GetPlanLimitsResponse{}, tenants.NotFound(err)
	}
	eff, err := s.plans.For(t.Plan, t.Override, s.clock.Now())
	if err != nil {
		return port.GetPlanLimitsResponse{}, err
	}
	return port.GetPlanLimitsResponse{
		Plan:                 eff.Plan,
		DeviceLimit:          eff.Devices,
		RulesPerDeviceLimit:  eff.RulesPerDevice,
		UserLimit:            eff.Users,
		SiteLimit:            eff.Sites,
		HistoryRetentionDays: eff.RetentionDays,
		AvailableChannels:    slices.Clone(eff.Channels),
		SMSQuotaPerMonth:     eff.SMSQuotaPerMonth,
		LimitsOverridden:     eff.Overridden,
		OverrideExpiresAt:    eff.OverrideExpiresAt,
	}, nil
}

// CheckUser — место для нового пользователя при приглашении (FR-11a;
// US-214) в транзакции tx с контекстом организации, в которой
// приглашение создаётся. Занятое — активные участники и действующие
// приглашения: приглашение занимает место до принятия, отзыва или
// истечения, иначе приглашений сверх предела было бы сколько угодно, и
// предел обходился бы их принятием. Отказ — apperr.QuotaExceeded с
// ресурсом, занятым и пределом (429 quota-exceeded).
func (s *Service) CheckUser(ctx context.Context, tx pgx.Tx) (domain.Usage, error) {
	return s.check(ctx, tx, domain.QuotaUsers, func(now time.Time) (int, error) {
		members, pending, err := s.counter.CountUsers(ctx, tx, now)
		return members + pending, err
	})
}

// CheckUserAccept — место для принимающего приглашение (FR-11a) в
// транзакции приёма: занятое — только активные участники (место
// принимаемого приглашения учтено при приглашении). Отказ возможен, если
// предел уменьшился после приглашения (истекло расширение, понижен
// тариф): тогда приглашения принимаются, пока есть места, в порядке
// приёма.
func (s *Service) CheckUserAccept(ctx context.Context, tx pgx.Tx) (domain.Usage, error) {
	return s.check(ctx, tx, domain.QuotaUsers, func(now time.Time) (int, error) {
		members, _, err := s.counter.CountUsers(ctx, tx, now)
		return members, err
	})
}

// check — общий механизм проверки предела ресурса r (C4 10e/07:
// «Проверки принимают транзакцию: проверка и создание объекта должны
// быть атомарны, иначе две параллельные операции превышают лимит»):
//
//  1. консультативная блокировка ресурса организации до конца
//     транзакции — «посчитать и добавить» атомарно для параллельных
//     операций, как у предела устройств (Device Identity);
//  2. предел — эффективный по тарифу организации контекста с учётом
//     неистёкшего расширения;
//  3. занятое — count; помещается ли ещё один объект.
//
// Объект создаётся в той же транзакции после check.
func (s *Service) check(ctx context.Context, tx pgx.Tx, r domain.QuotaResource, count func(now time.Time) (int, error)) (domain.Usage, error) {
	t, err := s.repo.Current(ctx, tx)
	if err != nil {
		return domain.Usage{}, err
	}
	if err := pg.AdvisoryXactLock(ctx, tx, lockKey(t.ID, r)); err != nil {
		return domain.Usage{}, err
	}
	u, err := s.usage(t, r, count)
	if err != nil {
		return domain.Usage{}, err
	}
	if !u.Allows(1) {
		return u, Exceeded(u)
	}
	return u, nil
}

// usage — занятое и предел ресурса r организации t.
func (s *Service) usage(t domain.Tenant, r domain.QuotaResource, count func(now time.Time) (int, error)) (domain.Usage, error) {
	now := s.clock.Now()
	eff, err := s.plans.For(t.Plan, t.Override, now)
	if err != nil {
		return domain.Usage{}, err
	}
	n, err := count(now)
	if err != nil {
		return domain.Usage{}, err
	}
	u := domain.Usage{Resource: r, Current: int32(min(n, 1<<31-1)), Overridden: eff.Overridden} // #nosec G115 -- ограничено сверху
	switch r {
	case domain.QuotaDevices:
		u.Limit = eff.Devices
	case domain.QuotaUsers:
		u.Limit = eff.Users
	case domain.QuotaSites:
		u.Limit = eff.Sites
	default:
		return domain.Usage{}, fmt.Errorf("tenant: неизвестный ресурс предела %q", r)
	}
	return u, nil
}

// Exceeded — отказ по исчерпанному пределу u: apperr.QuotaExceeded
// (429 quota-exceeded) с ресурсом, занятым и пределом для поля quota
// ответа и пояснением для человека (domain.QuotaDetail).
func Exceeded(u domain.Usage) error {
	return apperr.OverQuota(apperr.Quota{Resource: string(u.Resource), Current: u.Current, Limit: u.Limit},
		fmt.Errorf("%w: %s — занято %d из %d", domain.ErrQuotaExceeded, u.Resource, u.Current, u.Limit),
		domain.QuotaDetail(u))
}

// lockKey — ключ консультативной блокировки предела ресурса r
// организации tenantID: FNV-1a от имени ресурса и идентификатора
// организации. Ключи разных ресурсов различны — проверка пользователей
// не ждёт проверки площадок той же организации.
func lockKey(tenantID uuid.UUID, r domain.QuotaResource) int64 {
	h := fnv.New64a()
	// Запись в хеш не отказывает (hash.Hash: «It never returns an error»).
	_, _ = h.Write([]byte("quota/" + string(r) + "/"))
	_, _ = h.Write(tenantID[:])
	return int64(h.Sum64()) // #nosec G115 -- ключ блокировки, переполнение безразлично
}
