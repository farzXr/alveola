package permify

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// Authorizer — реализация порта authz.Authorizer движком Permify (R1.3.3;
// authorization-model.md, раздел 3; риск R-13: вторая реализация порта
// рядом с authz.Embedded). Вызывающий код не меняется: те же Check и
// AccessibleSites, тот же authz.Require поверх них.
//
// Отказ — по умолчанию (authorization-model.md, раздел 6): право, не
// объявленное у типа сущности, и чужая организация — false без обращения
// к движку; любая ошибка движка (недоступен, срок обращения истёк, ответ
// не разобран) — apperr.Unavailable, то есть 503 с Retry-After, а не
// 403/404: отказ инфраструктуры, замаскированный под «нет доступа», не
// виден ни показателю ошибок 5xx, ни клиенту, который вместо повтора
// решит, что права отобрали (риск R-7; 13-runbook.md, плейбук 4.11).
//
// Кэша решений здесь нет: положительные решения кэширует Gateway
// (internal/gateway/app/scope, 10a/07), где они и нужны и где их
// сбрасывают события смены ролей.
type Authorizer struct {
	client   *Client
	duration metric.Float64Histogram
}

// NewAuthorizer возвращает реализацию порта поверх клиента c. mp nil —
// глобальный провайдер метрик.
func NewAuthorizer(c *Client, mp metric.MeterProvider) (*Authorizer, error) {
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	// SLI движка (07-slo-catalog.md, раздел 5): Check P95 ≤ 20 мс,
	// AccessibleSites P95 ≤ 80 мс; доля result="unavailable" — оповещение
	// AL-AUTHZ-AVAIL.
	duration, err := mp.Meter("alveola/internal/platform/authz/permify").Float64Histogram("alveola_authz_request_duration",
		metric.WithUnit("s"),
		metric.WithDescription("Длительность обращений к движку авторизации"),
		metric.WithExplicitBucketBoundaries(0.002, 0.005, 0.01, 0.02, 0.04, 0.08, 0.16, 0.5, 1, 2))
	if err != nil {
		return nil, err
	}
	return &Authorizer{client: c, duration: duration}, nil
}

// Итоги обращения — значения метки result.
const (
	resultAllowed     = "allowed"
	resultDenied      = "denied"
	resultUnavailable = "unavailable"
)

// Check — authz.Authorizer.
func (a *Authorizer) Check(ctx context.Context, s authz.Subject, p authz.Permission, r authz.Resource) (bool, error) {
	if s.TenantID == uuid.Nil || s.UserID == uuid.Nil || r.ID == "" {
		return false, nil
	}
	if !HasPermission(string(r.Type), string(p)) {
		return false, nil
	}
	// Чужая организация — отказ без обращения к движку, как у Embedded.
	if r.Type == authz.ResourceOrganization && r.ID != s.TenantID.String() {
		return false, nil
	}
	start := time.Now()
	ok, err := a.client.Check(ctx, Entity{Type: string(r.Type), ID: r.ID}, string(p), user(s))
	a.record(ctx, "check", start, ok, err)
	if err != nil {
		return false, unavailable(err)
	}
	return ok, nil
}

// AccessibleSites — authz.Authorizer: роль организации с правом p —
// OrgWide (все площадки и нераспределённые устройства); иначе — площадки,
// на которых у субъекта есть право, перечнем LookupEntity (13a, раздел
// 6.2, п. 3: движок возвращает идентификаторы площадок, выборка устройств
// — запросом с фильтром по ним под RLS). Права устройства приводятся к
// праву площадки так же, как в Embedded.
func (a *Authorizer) AccessibleSites(ctx context.Context, s authz.Subject, p authz.Permission) (authz.SiteScope, error) {
	if s.TenantID == uuid.Nil || s.UserID == uuid.Nil {
		return authz.SiteScope{}, nil
	}
	base := sitePermission(p)
	if !HasPermission(TypeSite, string(base)) {
		return authz.SiteScope{}, nil
	}
	start := time.Now()
	orgWide, err := a.client.Check(ctx, Entity{Type: TypeOrganization, ID: s.TenantID.String()}, string(base), user(s))
	if err != nil {
		a.record(ctx, "accessible_sites", start, false, err)
		return authz.SiteScope{}, unavailable(err)
	}
	if orgWide {
		a.record(ctx, "accessible_sites", start, true, nil)
		return authz.SiteScope{OrgWide: true}, nil
	}
	ids, err := a.client.LookupEntity(ctx, TypeSite, string(base), user(s))
	a.record(ctx, "accessible_sites", start, len(ids) > 0, err)
	if err != nil {
		return authz.SiteScope{}, unavailable(err)
	}
	sites := make([]uuid.UUID, 0, len(ids))
	for _, raw := range ids {
		id, err := uuid.Parse(raw)
		if err != nil {
			// Идентификатор, который не порождал ни один модуль, — не
			// доступ: пропускается (сверка его удалит, R1.3.4).
			continue
		}
		sites = append(sites, id)
	}
	slices.SortFunc(sites, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	return authz.SiteScope{SiteIDs: sites}, nil
}

// Subjects — authz.SubjectLookup (R1.3.9; 10d/02): пользователи с правом
// p на ресурс r одним обратным запросом движка. Право, не объявленное у
// типа сущности, и чужая организация — пусто без обращения к движку;
// отказ движка — apperr.Unavailable (отбор получателей переходит к
// деградации, риск R-7). Организация субъектов — свойство отношений:
// пользователь другой организации отношения к ресурсу не имеет.
func (a *Authorizer) Subjects(ctx context.Context, tenantID uuid.UUID, p authz.Permission, r authz.Resource) ([]uuid.UUID, error) {
	if tenantID == uuid.Nil || r.ID == "" || !HasPermission(string(r.Type), string(p)) {
		return nil, nil
	}
	if r.Type == authz.ResourceOrganization && r.ID != tenantID.String() {
		return nil, nil
	}
	start := time.Now()
	raw, err := a.client.LookupSubject(ctx, Entity{Type: string(r.Type), ID: r.ID}, string(p), TypeUser)
	a.record(ctx, "lookup_subjects", start, len(raw) > 0, err)
	if err != nil {
		return nil, unavailable(err)
	}
	out := make([]uuid.UUID, 0, len(raw))
	for _, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			continue // субъект, которого не порождал ни один модуль, — не получатель
		}
		out = append(out, id)
	}
	slices.SortFunc(out, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	return out, nil
}

// sitePermission — право площадки, к которому приводится право
// устройства (authorization-model.md, раздел 1: device.manage =
// site.administer, device.acknowledge = site.operate).
func sitePermission(p authz.Permission) authz.Permission {
	if base, ok := devicePermissions[p]; ok {
		return base
	}
	return p
}

// devicePermissions — права устройства, выраженные правом площадки.
var devicePermissions = map[authz.Permission]authz.Permission{
	authz.PermManage:      authz.PermAdminister,
	authz.PermAcknowledge: authz.PermOperate,
}

func user(s authz.Subject) Subject { return Subject{Type: TypeUser, ID: s.UserID.String()} }

// unavailable — отказ движка в виде apperr.Unavailable (503).
func unavailable(err error) error {
	return apperr.Wrap(apperr.Unavailable, fmt.Errorf("authz: движок авторизации: %w", err))
}

func (a *Authorizer) record(ctx context.Context, op string, start time.Time, allowed bool, err error) {
	result := resultDenied
	switch {
	case err != nil:
		result = resultUnavailable
	case allowed:
		result = resultAllowed
	}
	a.duration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(
		attribute.String("op", op), attribute.String("result", result)))
}

// Проверка на этапе компиляции.
var (
	_ authz.Authorizer    = (*Authorizer)(nil)
	_ authz.SubjectLookup = (*Authorizer)(nil)
)
