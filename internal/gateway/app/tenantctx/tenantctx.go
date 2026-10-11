// Package tenantctx — контекст организации запроса (C4 L4
// 10a/05-tenant-context.puml): сверка {orgId} пути с организацией
// субъекта и проверка состояния организации ДО предела частоты и
// разрешения прав (statusCheckRule).
package tenantctx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/httpx"
	tenantport "alveola/internal/tenant/port"
)

// Context — организация и пользователь запроса. Роли организации здесь
// нет: она не читается из токена и разрешается на каждый запрос
// (platform/authz).
type Context struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	// Status, Plan — состояние и тариф организации (из кэша, не старше
	// срока кэша).
	Status tenantport.Status
	Plan   tenantport.Plan
}

type ctxKey struct{}

// WithContext помещает контекст организации в context.Context. Ключ
// неэкспортируемый: чужой пакет не подменит организацию запроса.
func WithContext(ctx context.Context, c Context) context.Context {
	return context.WithValue(ctx, ctxKey{}, c)
}

// FromContext — контекст организации запроса; false — маршрут без
// {orgId} либо запрос не прошёл Middleware.
func FromContext(ctx context.Context) (Context, bool) {
	c, ok := ctx.Value(ctxKey{}).(Context)
	return c, ok
}

var errNoContext = errors.New("tenantctx: контекст организации не установлен")

// Require — контекст организации обработчика маршрута с {orgId}. Его
// отсутствие означает обход Middleware — дефект регистрации маршрута;
// ответ тот же, что для чужой организации (NotFound), а не данные без
// проверки.
func Require(ctx context.Context) (Context, error) {
	c, ok := FromContext(ctx)
	if !ok {
		return Context{}, apperr.Wrap(apperr.NotFound, errNoContext)
	}
	return c, nil
}

// Tenants — чтение организации (порт модуля tenant).
type Tenants interface {
	GetTenant(ctx context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error)
}

// DefaultTTL — срок кэша состояния и тарифа организации (10a/05: оба
// меняются редко). Он же — задержка вступления блокировки в силу на
// одной реплике.
const DefaultTTL = 5 * time.Minute

// Binder — сверка организации и проверка её состояния.
type Binder struct {
	tenants Tenants
	clock   clock.Clock
	ttl     time.Duration

	mu    sync.Mutex
	cache map[uuid.UUID]entry
}

type entry struct {
	info tenantport.TenantInfo
	at   time.Time
}

// NewBinder возвращает Binder с кэшем состояния на ttl.
func NewBinder(tenants Tenants, clk clock.Clock, ttl time.Duration) *Binder {
	return &Binder{tenants: tenants, clock: clk, ttl: ttl, cache: map[uuid.UUID]entry{}}
}

var errOutOfScope = errors.New("tenantctx: организация пути не совпадает с организацией субъекта")

// Middleware сверяет {orgId} маршрута с организацией субъекта и проверяет
// состояние организации. Маршрут без {orgId} проходит без изменений.
// Ставится после аутентификации.
//
// Единственный источник tenant_id — субъект (00-conventions.md, раздел 9);
// параметр пути только сверяется с ним. Несовпадение, неразбираемый
// идентификатор и субъект без организации — apperr.NotFound, а не
// Forbidden: 403 подтвердил бы существование чужой организации (FR-51).
func (b *Binder) Middleware(pw httpx.ProblemWriter) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			org := r.PathValue("orgId")
			if org == "" {
				next.ServeHTTP(w, r)
				return
			}
			c, err := b.bind(r, org)
			if err != nil {
				pw.Write(w, r, err)
				return
			}
			next.ServeHTTP(w, r.WithContext(WithContext(r.Context(), c)))
		})
	}
}

func (b *Binder) bind(r *http.Request, org string) (Context, error) {
	p, ok := authn.FromContext(r.Context())
	if !ok {
		return Context{}, apperr.Wrap(apperr.Unauthenticated, errors.New("tenantctx: запрос не аутентифицирован"))
	}
	id, err := uuid.Parse(org)
	if err != nil || p.TenantID == uuid.Nil || id != p.TenantID {
		return Context{}, apperr.Wrap(apperr.NotFound, errOutOfScope)
	}
	info, err := b.tenant(r.Context(), id)
	if err != nil {
		return Context{}, err
	}
	if err := CheckStatus(info.Status, r.Method, r.Pattern); err != nil {
		return Context{}, err
	}
	return Context{TenantID: id, UserID: p.UserID, Status: info.Status, Plan: info.Plan}, nil
}

// tenant — организация из кэша либо из модуля tenant. Организации нет
// (удалена) — NotFound от порта.
func (b *Binder) tenant(ctx context.Context, id uuid.UUID) (tenantport.TenantInfo, error) {
	now := b.clock.Now()
	b.mu.Lock()
	e, ok := b.cache[id]
	b.mu.Unlock()
	if ok && now.Sub(e.at) < b.ttl {
		return e.info, nil
	}
	resp, err := b.tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: id})
	if err != nil {
		if apperr.KindOf(err) == apperr.Internal {
			err = apperr.Wrap(apperr.Unavailable, fmt.Errorf("tenantctx: состояние организации: %w", err))
		}
		return tenantport.TenantInfo{}, err
	}
	b.mu.Lock()
	b.cache[id] = entry{info: resp.Tenant, at: now}
	b.mu.Unlock()
	return resp.Tenant, nil
}

// Invalidate сбрасывает кэш организации: состояние изменилось на этой
// реплике (подтверждение адреса владельца, R0.4.3), и ждать истечения
// срока незачем.
func (b *Binder) Invalidate(tenantID uuid.UUID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.cache, tenantID)
}

// Ошибки состояния. Тексты — для журнала; клиент различает случаи по
// type ответа (tenant-suspended, tenant-blocked).
var (
	errSuspended = errors.New("tenantctx: организация приостановлена — изменения недоступны")
	errBlocked   = errors.New("tenantctx: организация заблокирована администратором")
)

// exportPatterns — операции, доступные и заблокированной организации:
// выгрузка собственных данных (право субъекта данных не зависит от
// блокировки, 10a/05).
var exportPatterns = map[string]bool{
	"POST /api/v1/organizations/{orgId}/data-requests": true,
}

// CheckStatus — поведение по состоянию организации (10a/05,
// statusCheckRule; 14-pricing-model.md, раздел 3.1):
//
//   - PENDING_VERIFICATION, TRIAL, ACTIVE — обслуживание в полном объёме
//     (что недоступно неподтверждённой организации — привязка устройств —
//     решает владелец данных);
//   - SUSPENDED_NONPAYMENT, PENDING_DELETION — только чтение (и оплата —
//     с появлением её операций, R3); изменяющие — 403 tenant-suspended;
//   - BLOCKED_ADMIN — отказ всех операций, кроме выгрузки собственных
//     данных: 403 tenant-blocked.
//
// Неизвестное состояние — отказ, а не обслуживание: умолчание в
// безопасную сторону.
func CheckStatus(status tenantport.Status, method, pattern string) error {
	switch status {
	case tenantport.StatusPendingVerification, tenantport.StatusTrial, tenantport.StatusActive:
		return nil
	case tenantport.StatusSuspendedNonpayment, tenantport.StatusPendingDeletion:
		if method == http.MethodGet || method == http.MethodHead {
			return nil
		}
		return apperr.Wrap(apperr.TenantSuspended, errSuspended)
	case tenantport.StatusBlockedAdmin:
		if exportPatterns[pattern] {
			return nil
		}
		return apperr.Wrap(apperr.TenantBlocked, errBlocked)
	default:
		return apperr.Wrap(apperr.TenantBlocked, fmt.Errorf("tenantctx: неизвестное состояние организации %q", status))
	}
}
