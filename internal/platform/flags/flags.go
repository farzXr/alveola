// Package flags — признаки функциональности по организации
// (13a-technology-stack.md, раздел 11.2; R1.8.3): служба flagd
// отдельным процессом и клиент OpenFeature.
//
// Признак вычисляется для организации — контекст оценки несёт её
// идентификатор (targetingKey и атрибут tenantId), — а не глобально:
// ключевое требование 13a, раздел 11.2, ради которого признак не хранится
// в ConfigMap приложения. Правила (перечень организаций, у которых признак
// включён) живут в файле признаков flagd (deploy/flagd/flags.json) и
// меняются без перезапуска приложения.
//
// Связь с flagd — протокол удалённой оценки OpenFeature (OFREP, HTTP,
// порт 8016) и поставщик go-sdk-contrib/providers/ofrep, а не поставщик
// flagd по gRPC: тот тянет за собой ядро flagd, connect-go, zap и
// порождённые модули buf ради режима оценки в процессе, который
// платформе не нужен (признаки спрашиваются при входе, а не на каждый
// запрос). Правила вычисляет сам flagd в обоих случаях.
package flags

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/open-feature/go-sdk-contrib/providers/ofrep"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/open-feature/go-sdk/openfeature/isolated"

	"alveola/internal/platform/config"
)

// CorporateSSO — вход через корпоративный провайдер идентификации
// организации (FR-3, US-102; R1.8.3). Выключен по умолчанию: включается
// организации добавлением её идентификатора в правило признака.
const CorporateSSO = "corporate-sso"

// TenantAttribute — атрибут контекста оценки с идентификатором
// организации; на него ссылаются правила файла признаков
// ({"var": "tenantId"}).
const TenantAttribute = "tenantId"

// Flags — оценка признаков (порт платформы; модули объявляют у себя
// узкий интерфейс того же вида).
type Flags interface {
	// Enabled — включён ли признак flag для организации tenantID.
	// Признака нет в файле — выключен (false, nil). Отказ службы —
	// ошибка: решение «выключено» при отказе принимает вызывающий, а не
	// пакет, — иначе отказ flagd был бы неотличим от выключенного
	// признака в журналах и показателях.
	Enabled(ctx context.Context, flag string, tenantID uuid.UUID) (bool, error)
}

// Off — служба признаков не подключена (flags.ofrep_url пуст): все
// признаки выключены. Возможность за признаком недоступна, а не включена.
type Off struct{}

// Enabled — Flags: всегда false.
func (Off) Enabled(context.Context, string, uuid.UUID) (bool, error) { return false, nil }

// Client — признаки из flagd через OpenFeature.
type Client struct {
	api    *openfeature.EvaluationAPI
	client *openfeature.Client
}

// domain — домен клиента OpenFeature в собственном экземпляре API.
const domain = "alveola"

// New возвращает признаки по разделу flags. Пустой OFREPURL — Off.
// Экземпляр API OpenFeature — собственный (isolated.NewAPI), а не
// глобальный: несколько клиентов в одном процессе (тесты с разными
// службами) не подменяют поставщика друг другу.
func New(ctx context.Context, cfg config.Flags) (Flags, error) {
	if cfg.OFREPURL == "" {
		return Off{}, nil
	}
	provider := ofrep.NewProvider(cfg.OFREPURL, ofrep.WithClient(&http.Client{Timeout: cfg.Timeout}))
	api := isolated.NewAPI()
	if err := api.SetProviderAndWait(ctx, provider, openfeature.WithDomain(domain)); err != nil {
		return nil, fmt.Errorf("flags: поставщик OFREP: %w", err)
	}
	return &Client{api: api, client: api.NewClient(openfeature.WithDomain(domain))}, nil
}

// Enabled — Flags.
func (c *Client) Enabled(ctx context.Context, flag string, tenantID uuid.UUID) (bool, error) {
	if tenantID == uuid.Nil {
		return false, errors.New("flags: признак оценивается для организации, она не задана")
	}
	evalCtx := openfeature.NewEvaluationContext(tenantID.String(), map[string]any{TenantAttribute: tenantID.String()})
	d, err := c.client.BooleanValueDetails(ctx, flag, false, evalCtx)
	if err != nil {
		if d.ErrorCode == openfeature.FlagNotFoundCode {
			return false, nil
		}
		return false, fmt.Errorf("flags: признак %s: %w", flag, err)
	}
	return d.Value, nil
}

// Close освобождает поставщика.
func (c *Client) Close(ctx context.Context) error { return c.api.Shutdown(ctx) }
