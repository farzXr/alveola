package app

import (
	"context"

	"alveola/internal/identity/app/profiles"
	"alveola/internal/identity/app/recovery"
	"alveola/internal/identity/port"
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
}

// New собирает сервис модуля. emails — поле адреса профиля (R0.10.8);
// recovery — восстановление доступа; его цикл обработки
// (recovery.Service.Run) запускает приложение.
func New(pool *pg.Pool, repo profiles.Repository, emails profiles.Emails, rec *recovery.Service, clk clock.Clock) *Service {
	return &Service{profiles: profiles.New(pool, repo, emails, clk), recovery: rec}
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
