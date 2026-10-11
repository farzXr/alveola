package app

import (
	"context"

	"alveola/internal/identity/app/profiles"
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
}

// New собирает сервис модуля.
func New(pool *pg.Pool, repo profiles.Repository, clk clock.Clock) *Service {
	return &Service{profiles: profiles.New(pool, repo, clk)}
}

// ResolveSubject — port.Identity.
func (s *Service) ResolveSubject(ctx context.Context, req port.ResolveSubjectRequest) (port.ResolveSubjectResponse, error) {
	return s.profiles.ResolveSubject(ctx, req)
}

// Проверка на этапе компиляции.
var _ port.Identity = (*Service)(nil)
