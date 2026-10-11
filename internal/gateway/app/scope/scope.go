// Package scope — решения о доступе Gateway с кэшем положительных
// решений (C4 L4 10a/06-scope-resolver.puml, 10a/07-decision-cache.puml;
// R1.3.3).
//
// Cached — тот же порт authz.Authorizer, что и движок, поэтому
// обработчики Gateway (authz.Require в httpin) не меняются: кэш
// подставляется в cmd/ вокруг реализации-движка.
//
// Кэшируется только «разрешено» и только точечная проверка: метода
// записи отказа в порте кэша нет — отказ невозможно закэшировать по
// ошибке, а кэш отказов позволил бы «зафиксировать» отказ до выдачи права
// (10a/07, примечание к RedisCache). Срок жизни задаёт сам кэш (25 с):
// сумма с задержкой публикации отзыва (≤ 5 с) — обещанное окно отзыва
// ≤ 30 с (authorization-model.md, раздел 6.1).
package scope

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/platform/authz"
)

// Key — ключ решения. Включает организацию: совпадение идентификаторов
// ресурсов разных организаций иначе дало бы межорганизационную утечку
// решения (10a/07, Key).
type Key struct {
	TenantID   uuid.UUID
	UserID     uuid.UUID
	Permission authz.Permission
	Resource   authz.Resource
}

// DecisionCache — кэш положительных решений (10a/07). Порт объявлен
// здесь, в пакете-потребителе, а не рядом с реализацией
// (internal/gateway/adapter/cache).
type DecisionCache interface {
	// Get — есть ли действующее положительное решение.
	Get(ctx context.Context, k Key) (bool, error)
	// PutAllow сохраняет положительное решение на срок, заданный кэшем.
	PutAllow(ctx context.Context, k Key) error
	// InvalidateSubject сбрасывает решения пользователя в организации:
	// смена роли и исключение (TC-NFR-SEC7-03).
	InvalidateSubject(ctx context.Context, tenantID, userID uuid.UUID) error
	// InvalidateResource сбрасывает решения по ресурсу: изменения со
	// стороны ресурса (отвязка устройства, смена площадки) сброс по
	// субъекту не покрывает (10a/07, invalidateResourceRule).
	InvalidateResource(ctx context.Context, tenantID uuid.UUID, r authz.Resource) error
	// InvalidateTenant сбрасывает все решения организации — когда
	// перечислить затронутые ресурсы дороже.
	InvalidateTenant(ctx context.Context, tenantID uuid.UUID) error
}

// Revocations — метки отзыва прав (R1.3.11; authorization-model.md,
// раздел 6.1): момент фиксации отзыва, поставленный по событию
// tenant.member.changed, забирается первым отказом субъекту.
type Revocations interface {
	// TakeRevoked — момент отзыва прав субъекта и снятие метки; false —
	// метки нет.
	TakeRevoked(ctx context.Context, tenantID, userID uuid.UUID) (time.Time, bool, error)
}

// RevocationMetric — сквозное окно отзыва прав: от фиксации транзакции
// отзыва до первого отказа субъекту (07-slo-catalog.md, раздел 5; SLO
// P95 ≤ 30 с; оповещение AL-AUTHZ-REVOKE). В /metrics —
// alveola_authz_revocation_effective_seconds.
const RevocationMetric = "alveola_authz_revocation_effective"

// Cached — authz.Authorizer с кэшем положительных решений точечной
// проверки. AccessibleSites не кэшируется: перечень площадок — основа
// предиката выборки, и устаревший перечень расширил бы выборку целиком.
type Cached struct {
	inner   authz.Authorizer
	cache   DecisionCache
	logger  *slog.Logger
	lookups metric.Int64Counter
	// revocations, revocation — метки отзыва и гистограмма окна отзыва
	// (TrackRevocations); nil — окно не измеряется.
	revocations Revocations
	revocation  metric.Float64Histogram
	now         func() time.Time
}

// NewCached оборачивает реализацию порта inner кэшем cache. mp nil —
// глобальный провайдер метрик.
func NewCached(inner authz.Authorizer, cache DecisionCache, logger *slog.Logger, mp metric.MeterProvider) (*Cached, error) {
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	lookups, err := mp.Meter("alveola/internal/gateway/app/scope").Int64Counter("alveola_gateway_decision_cache_lookups",
		metric.WithDescription("Обращения к кэшу решений о доступе по исходу: hit, miss, error"))
	if err != nil {
		return nil, err
	}
	revocation, err := mp.Meter("alveola/internal/gateway/app/scope").Float64Histogram(RevocationMetric,
		metric.WithUnit("s"),
		metric.WithDescription("Окно отзыва прав: от фиксации отзыва до первого отказа субъекту"),
		metric.WithExplicitBucketBoundaries(0.5, 1, 2, 5, 10, 15, 20, 25, 30, 45, 60, 120))
	if err != nil {
		return nil, err
	}
	return &Cached{inner: inner, cache: cache, logger: logger, lookups: lookups, revocation: revocation,
		now: time.Now}, nil
}

// TrackRevocations включает измерение окна отзыва прав по меткам r
// (R1.3.11): первый отказ субъекту после метки — наблюдение гистограммы
// RevocationMetric.
func (c *Cached) TrackRevocations(r Revocations) { c.revocations = r }

// Check — authz.Authorizer. Отказ кэша — промах (решение запрашивается у
// движка), а не отказ в доступе и не разрешение: кэш — оптимизация, на
// корректность он влиять не должен.
func (c *Cached) Check(ctx context.Context, s authz.Subject, p authz.Permission, r authz.Resource) (bool, error) {
	k := Key{TenantID: s.TenantID, UserID: s.UserID, Permission: p, Resource: r}
	hit, err := c.cache.Get(ctx, k)
	switch {
	case err != nil:
		c.count(ctx, "error")
		c.logger.WarnContext(ctx, "кэш решений недоступен: решение запрашивается у движка", "err", err)
	case hit:
		c.count(ctx, "hit")
		return true, nil
	default:
		c.count(ctx, "miss")
	}
	ok, err := c.inner.Check(ctx, s, p, r)
	if err != nil {
		return false, err
	}
	if !ok {
		c.observeRevocation(ctx, s)
		return false, nil
	}
	if err := c.cache.PutAllow(ctx, k); err != nil {
		c.logger.WarnContext(ctx, "кэш решений: положительное решение не сохранено", "err", err)
	}
	return true, nil
}

// AccessibleSites — authz.Authorizer, без кэша.
func (c *Cached) AccessibleSites(ctx context.Context, s authz.Subject, p authz.Permission) (authz.SiteScope, error) {
	return c.inner.AccessibleSites(ctx, s, p)
}

// errNoLookup — реализация под кэшем не перечисляет субъектов.
var errNoLookup = errors.New("scope: движок под кэшем не поддерживает обратный запрос")

// Subjects — authz.SubjectLookup без кэша (R1.3.9): перечень получателей
// оповещения не кэшируется по той же причине, что AccessibleSites, —
// устаревший перечень расширил бы круг адресатов.
func (c *Cached) Subjects(ctx context.Context, tenantID uuid.UUID, p authz.Permission, r authz.Resource) ([]uuid.UUID, error) {
	l, ok := c.inner.(authz.SubjectLookup)
	if !ok {
		return nil, errNoLookup
	}
	return l.Subjects(ctx, tenantID, p, r)
}

// observeRevocation — отказ субъекту s: если его права отзывались и метка
// ещё не снята, окно отзыва — от её момента до этого отказа
// (authorization-model.md, раздел 6.1: «Gateway при отказе публикует
// authz_revocation_effective_seconds с этой метки»). Отказ хранилища меток
// на решение не влияет.
func (c *Cached) observeRevocation(ctx context.Context, s authz.Subject) {
	if c.revocations == nil {
		return
	}
	at, ok, err := c.revocations.TakeRevoked(ctx, s.TenantID, s.UserID)
	if err != nil {
		c.logger.WarnContext(ctx, "метка отзыва прав не прочитана", "err", err)
		return
	}
	if ok {
		c.revocation.Record(ctx, max(c.now().Sub(at), 0).Seconds())
	}
}

func (c *Cached) count(ctx context.Context, result string) {
	c.lookups.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}

// Проверка на этапе компиляции.
var (
	_ authz.Authorizer    = (*Cached)(nil)
	_ authz.SubjectLookup = (*Cached)(nil)
)
