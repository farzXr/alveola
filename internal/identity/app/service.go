package app

import (
	"context"
	"errors"

	"alveola/internal/identity/app/erasure"
	"alveola/internal/identity/app/profiles"
	"alveola/internal/identity/app/recovery"
	"alveola/internal/identity/app/sso"
	"alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// Service реализует входящий порт port.Identity внутри процесса (R0–R1;
// go-module-structure.md, раздел 2.1): методы порта распределены по
// прикладным сервисам, как компоненты на диаграммах 10g. На R2 тот же
// порт реализует gRPC-клиент.
type Service struct {
	profiles *profiles.Service
	recovery *recovery.Service
	// erasure — удаление учётных записей и профилей организации (R1.5.3).
	erasure *erasure.Service
	// sso — федерация корпоративного провайдера идентификации (R1.8.3);
	// nil — не подключена (служебные подкоманды).
	sso *sso.Manager
}

// Repository — хранилище профилей (adapter/repo.ProfileRepo).
type Repository interface {
	profiles.Repository
	erasure.Repository
}

// New собирает сервис модуля. emails — поле адреса профиля (R0.10.8);
// recovery — восстановление доступа; его цикл обработки
// (recovery.Service.Run) запускает приложение. accounts —
// административный API поставщика идентичности для удаления учётных
// записей (R1.5.3); nil — удаление недоступно.
func New(pool *pg.Pool, repo Repository, emails profiles.Emails, rec *recovery.Service, accounts erasure.Accounts,
	clk clock.Clock) *Service {
	return &Service{profiles: profiles.New(pool, repo, emails, clk), recovery: rec, erasure: erasure.New(pool, repo, accounts, clk)}
}

// WithSSO подключает федерацию корпоративного провайдера идентификации
// (R1.8.3) и возвращает тот же сервис.
func (s *Service) WithSSO(m *sso.Manager) *Service {
	s.sso = m
	return s
}

var errNoSSO = errors.New("identity: федерация провайдера идентификации не подключена")

// GetSsoConfig — port.Identity (R1.8.3).
func (s *Service) GetSsoConfig(ctx context.Context, req port.GetSsoConfigRequest) (port.GetSsoConfigResponse, error) {
	if s.sso == nil {
		return port.GetSsoConfigResponse{}, apperr.Wrap(apperr.Unavailable, errNoSSO)
	}
	return s.sso.GetSsoConfig(ctx, req)
}

// UpdateSsoConfig — port.Identity (R1.8.3).
func (s *Service) UpdateSsoConfig(ctx context.Context, req port.UpdateSsoConfigRequest) (port.UpdateSsoConfigResponse, error) {
	if s.sso == nil {
		return port.UpdateSsoConfigResponse{}, apperr.Wrap(apperr.Unavailable, errNoSSO)
	}
	return s.sso.UpdateSsoConfig(ctx, req)
}

// CheckFederatedLogin — port.Identity (R1.8.3). Без федерации вход через
// провайдера не допускается (Forbidden), а не «служба недоступна»:
// процесс, собранный без неё, федерированных входов не принимает.
func (s *Service) CheckFederatedLogin(ctx context.Context, req port.CheckFederatedLoginRequest) (port.CheckFederatedLoginResponse, error) {
	if s.sso == nil {
		return port.CheckFederatedLoginResponse{}, apperr.Wrap(apperr.Forbidden, errNoSSO)
	}
	return s.sso.CheckFederatedLogin(ctx, req)
}

// DeleteUser — port.Identity (R1.5.5).
func (s *Service) DeleteUser(ctx context.Context, req port.DeleteUserRequest) (port.DeleteUserResponse, error) {
	return s.erasure.DeleteUser(ctx, req)
}

// DeleteByTenant — port.Identity.
func (s *Service) DeleteByTenant(ctx context.Context, req port.DeleteByTenantRequest) (port.DeleteByTenantResponse, error) {
	return s.erasure.DeleteByTenant(ctx, req)
}

// RequestPasswordReset — port.Identity.
func (s *Service) RequestPasswordReset(ctx context.Context, req port.RequestPasswordResetRequest) (port.RequestPasswordResetResponse, error) {
	return s.recovery.RequestPasswordReset(ctx, req)
}

// ResolveSubject — port.Identity.
func (s *Service) ResolveSubject(ctx context.Context, req port.ResolveSubjectRequest) (port.ResolveSubjectResponse, error) {
	return s.profiles.ResolveSubject(ctx, req)
}

// Проверка на этапе компиляции.
var _ port.Identity = (*Service)(nil)
