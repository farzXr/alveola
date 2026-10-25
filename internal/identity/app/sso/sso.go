// Package sso — настройка федерации корпоративного провайдера
// идентификации организации и допуск входа через него (FR-3, US-102;
// C4 L4 10g/05-sso-broker-config.puml, Manager; R1.8.3).
//
// Сам вход идёт «браузер → Keycloak → провайдер организации» и платформу
// не затрагивает (10g/05, примечание к Manager): модуль регистрирует
// провайдера в управляемом realm и отвечает Gateway, допустим ли вход
// через него, до перенаправления к провайдеру и после возврата.
//
// Порядок проверок (10g/05, Manager): тариф допускает федерацию (только
// Enterprise, 14-pricing-model.md, раздел 2) → признак corporate-sso
// организации включён (flagd; perTenantRule — организация с неверно
// настроенным провайдером не ломает вход остальным) → настройки
// провайдера. Признак не заменяет тариф: он служит поэтапному включению
// возможности, а не продаже (PlanLookup, «Исправление»).
package sso

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/identity/domain"
	"alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/flags"
	"alveola/internal/platform/pg"
	tenantport "alveola/internal/tenant/port"
)

// BrokerAdmin — регистрация провайдеров в управляемом realm (10g/05,
// BrokerAdmin; реализация — adapter/idp.KeycloakAdmin).
type BrokerAdmin interface {
	// UpsertIdentityProvider создаёт либо изменяет провайдера p вместе с
	// его преобразователями (закрытый перечень). Keycloak отверг
	// настройки (метаданные недоступны или неверны) — ошибка с
	// domain.ErrProviderRejected; недоступен — apperr.Unavailable.
	UpsertIdentityProvider(ctx context.Context, p domain.IdentityProvider) error
	// DeleteIdentityProvider удаляет провайдера; его нет — не ошибка.
	DeleteIdentityProvider(ctx context.Context, alias string) error
}

// FeatureFlags — признаки функциональности по организации (10g/05,
// FeatureFlags; реализация — platform/flags).
type FeatureFlags interface {
	Enabled(ctx context.Context, flag string, tenantID uuid.UUID) (bool, error)
}

// Tenants — тариф организации (10g/05, PlanLookup): порт модуля tenant.
type Tenants interface {
	GetTenant(ctx context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error)
}

// Repository — настройки федерации (исходящий порт; реализация —
// adapter/repo.SSORepo). Работает в транзакции организации.
type Repository interface {
	// Lock сериализует изменения настроек организации контекста: строки
	// при первой настройке ещё нет, и FOR UPDATE её не блокирует.
	Lock(ctx context.Context, tx pgx.Tx) error
	// Get — настройки организации контекста; нет — domain.ErrSSONotConfigured.
	Get(ctx context.Context, tx pgx.Tx) (domain.SSOConfig, error)
	// Save создаёт либо заменяет настройки.
	Save(ctx context.Context, tx pgx.Tx, c domain.SSOConfig) error
	// MarkVerified переводит PENDING_VERIFICATION в ACTIVE с отметкой at;
	// в ином состоянии — без изменений.
	MarkVerified(ctx context.Context, tx pgx.Tx, at time.Time) error
}

// Deps — зависимости Manager.
type Deps struct {
	Pool    *pg.Pool
	Repo    Repository
	Broker  BrokerAdmin
	Flags   FeatureFlags
	Tenants Tenants
	Clock   clock.Clock
	Logger  *slog.Logger
	// PublicBaseURL — источник веб-клиента (http.public_base_url): из него
	// строится адрес входа через провайдера организации (loginUrl).
	PublicBaseURL string
	// AllowHTTPMetadata — метаданные провайдера по http:// (app.env = dev,
	// тесты); вне dev — только https://.
	AllowHTTPMetadata bool
}

// Manager — федерация провайдеров организаций.
type Manager struct{ d Deps }

// New возвращает Manager. Broker == nil — административный API Keycloak
// не подключён (служебные подкоманды): изменение настроек — Unavailable.
func New(d Deps) *Manager { return &Manager{d: d} }

var (
	errNoBroker      = errors.New("identity: административный API Keycloak не подключён")
	errPlan          = errors.New("identity: федерация провайдера идентификации — только тариф Enterprise")
	errFlag          = errors.New("identity: признак corporate-sso организации выключен")
	errUnknownAlias  = errors.New("identity: псевдоним не провайдера организации")
	errDisabled      = errors.New("identity: федерация организации не настроена, выключена или в ошибке")
	errDomain        = errors.New("identity: адрес не из заявленных доменов организации")
	errForeignTenant = errors.New("identity: учётная запись привязана к другой организации")
)

// LoginURL — адрес входа через провайдера организации, который раздаёт
// администратор (loginUrl): страница входа веб-клиента с псевдонимом.
// Страница показывает кнопку «Войти через SSO» и запоминает псевдоним для
// следующих входов (US-102).
func LoginURL(publicBaseURL, alias string) string {
	return strings.TrimSuffix(publicBaseURL, "/") + "/login?sso=" + url.QueryEscape(alias)
}

// available — тариф и признак организации (10g/05, порядок проверок 1–2).
func (m *Manager) available(ctx context.Context, tenantID uuid.UUID) error {
	t, err := m.d.Tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: tenantID})
	if err != nil {
		return err
	}
	if t.Tenant.Plan != tenantport.PlanEnterprise {
		return apperr.Explained(apperr.PlanFeatureUnavailable, errPlan,
			"Вход через корпоративный SSO доступен на тарифе Enterprise.")
	}
	on, err := m.d.Flags.Enabled(ctx, flags.CorporateSSO, tenantID)
	if err != nil {
		return apperr.Wrap(apperr.Unavailable, fmt.Errorf("identity: признак corporate-sso: %w", err))
	}
	if !on {
		return apperr.Explained(apperr.PlanFeatureUnavailable, errFlag,
			"Вход через корпоративный SSO для организации ещё не включён: обратитесь в поддержку.")
	}
	return nil
}

// GetSsoConfig — port.Identity.
func (m *Manager) GetSsoConfig(ctx context.Context, req port.GetSsoConfigRequest) (port.GetSsoConfigResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetSsoConfigResponse{}, apperr.New(apperr.Invalid, "identity: не задана организация")
	}
	if err := m.available(ctx, req.TenantID); err != nil {
		return port.GetSsoConfigResponse{}, err
	}
	var c domain.SSOConfig
	err := m.d.Pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		c, err = m.current(ctx, tx, req.TenantID)
		return err
	})
	if err != nil {
		return port.GetSsoConfigResponse{}, fmt.Errorf("identity: настройки федерации: %w", err)
	}
	return port.GetSsoConfigResponse{Config: m.info(c)}, nil
}

// current — настройки организации либо «не настроено».
func (m *Manager) current(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (domain.SSOConfig, error) {
	c, err := m.d.Repo.Get(ctx, tx)
	if errors.Is(err, domain.ErrSSONotConfigured) {
		return domain.NotConfigured(tenantID), nil
	}
	return c, err
}

// UpdateSsoConfig — port.Identity. Провайдер регистрируется в Keycloak
// внутри транзакции организации под её блокировкой: два одновременных
// изменения не регистрируют разные настройки в разном порядке в Keycloak
// и в хранилище. Регистрация, отвергнутая Keycloak, сохраняется со
// статусом ERROR и причиной (ответ 200 с status error — контракт), а
// недоступность Keycloak откатывает изменение (503).
func (m *Manager) UpdateSsoConfig(ctx context.Context, req port.UpdateSsoConfigRequest) (port.UpdateSsoConfigResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.UpdateSsoConfigResponse{}, apperr.New(apperr.Invalid, "identity: не задана организация")
	}
	if req.IfMatch == "" {
		return port.UpdateSsoConfigResponse{}, apperr.New(apperr.PreconditionRequired, "identity: изменение настроек федерации без If-Match")
	}
	if err := m.available(ctx, req.TenantID); err != nil {
		return port.UpdateSsoConfigResponse{}, err
	}
	if m.d.Broker == nil {
		return port.UpdateSsoConfigResponse{}, apperr.Wrap(apperr.Unavailable, errNoBroker)
	}
	in := domain.SSOInput{
		Enabled: req.Config.Enabled, Protocol: req.Config.Protocol, MetadataURL: req.Config.MetadataURL,
		ClientID: req.Config.ClientID, ClientSecret: req.ClientSecret, AllowedEmailDomains: req.Config.AllowedEmailDomains,
	}
	var saved domain.SSOConfig
	err := m.d.Pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		if err := m.d.Repo.Lock(ctx, tx); err != nil {
			return err
		}
		prev, err := m.current(ctx, tx, req.TenantID)
		if err != nil {
			return err
		}
		if prev.ETag() != req.IfMatch {
			return apperr.New(apperr.PreconditionFailed, "identity: настройки федерации изменены другим запросом")
		}
		norm, vs := in.Normalize(prev, m.d.AllowHTTPMetadata)
		if len(vs) > 0 {
			out := make([]apperr.Violation, 0, len(vs))
			for _, v := range vs {
				out = append(out, apperr.Violation{Pointer: v.Pointer, Detail: v.Detail, Code: v.Code})
			}
			return apperr.InvalidInput(out...)
		}
		now := m.d.Clock.Now()
		err = m.d.Broker.UpsertIdentityProvider(ctx, norm.Provider(req.TenantID))
		switch {
		case err == nil:
			saved = norm.Apply(prev, now)
		case errors.Is(err, domain.ErrProviderRejected):
			m.d.Logger.WarnContext(ctx, "Keycloak отверг регистрацию провайдера организации",
				"tenant_id", req.TenantID, "err", err)
			saved = norm.Failed(prev, rejectionReason(err), now)
		default:
			return err
		}
		saved.TenantID = req.TenantID
		return m.d.Repo.Save(ctx, tx, saved)
	})
	if err != nil {
		return port.UpdateSsoConfigResponse{}, fmt.Errorf("identity: изменение настроек федерации: %w", err)
	}
	return port.UpdateSsoConfigResponse{Config: m.info(saved)}, nil
}

// rejectionReason — причина отказа Keycloak для lastError: текст после
// сигнальной ошибки, без адресов запросов и секретов.
func rejectionReason(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, domain.ErrProviderRejected.Error()); i >= 0 {
		msg = strings.TrimLeft(msg[i+len(domain.ErrProviderRejected.Error()):], ": ")
	}
	if msg == "" {
		msg = "Keycloak отверг настройки провайдера"
	}
	return msg
}

// CheckFederatedLogin — port.Identity. Отказ любой проверки — один вид
// (Forbidden): причину пользователю показывает Gateway общим текстом, а в
// журнал она попадает здесь.
func (m *Manager) CheckFederatedLogin(ctx context.Context, req port.CheckFederatedLoginRequest) (port.CheckFederatedLoginResponse, error) {
	tenantID, ok := domain.TenantFromAlias(req.IdpAlias)
	if !ok {
		return port.CheckFederatedLoginResponse{}, apperr.Wrap(apperr.Forbidden, errUnknownAlias)
	}
	if err := m.available(ctx, tenantID); err != nil {
		if k := apperr.KindOf(err); k == apperr.Unavailable || k == apperr.Internal {
			return port.CheckFederatedLoginResponse{}, err
		}
		return port.CheckFederatedLoginResponse{}, m.refuse(ctx, tenantID, err)
	}
	err := m.d.Pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		c, err := m.current(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if c.Status == domain.SSONotConfigured || c.Status == domain.SSOError || !c.Enabled {
			return apperr.Wrap(apperr.Forbidden, errDisabled)
		}
		if !req.Completed {
			return nil
		}
		// Фиксированный преобразователь выставляет tenant_id организации
		// провайдера при каждом входе (T-30); иное значение — учётная
		// запись другой организации, вошедшая через этого провайдера
		// (связывание, выполненное вручную в консоли Keycloak), или
		// неверная настройка realm. Вход не допускается в обоих случаях.
		if req.TenantID != tenantID {
			return apperr.Wrap(apperr.Forbidden, errForeignTenant)
		}
		if !c.AllowsEmail(req.Email) {
			return apperr.Wrap(apperr.Forbidden, errDomain)
		}
		return m.d.Repo.MarkVerified(ctx, tx, m.d.Clock.Now())
	})
	if apperr.KindOf(err) == apperr.Forbidden {
		return port.CheckFederatedLoginResponse{}, m.refuse(ctx, tenantID, err)
	}
	if err != nil {
		return port.CheckFederatedLoginResponse{}, fmt.Errorf("identity: допуск входа через провайдера: %w", err)
	}
	return port.CheckFederatedLoginResponse{TenantID: tenantID}, nil
}

// refuse — отказ во входе через провайдера с записью причины в журнал.
func (m *Manager) refuse(ctx context.Context, tenantID uuid.UUID, cause error) error {
	m.d.Logger.InfoContext(ctx, "вход через корпоративного провайдера не допущен", "tenant_id", tenantID, "reason", cause.Error())
	return apperr.Wrap(apperr.Forbidden, cause)
}

// info — настройки в типах порта.
func (m *Manager) info(c domain.SSOConfig) port.SsoConfig {
	return port.SsoConfig{
		Enabled: c.Enabled, Protocol: c.Protocol, MetadataURL: c.MetadataURL, ClientID: c.ClientID,
		AllowedEmailDomains: c.AllowedEmailDomains, IdpAlias: c.Alias(), LoginURL: LoginURL(m.d.PublicBaseURL, c.Alias()),
		Status: c.Status, LastError: c.LastError, VerifiedAt: c.VerifiedAt, ETag: c.ETag(),
	}
}
