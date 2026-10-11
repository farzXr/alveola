// Package profiles — профили пользователей (C4 L4
// 10g/03-profile-provisioner.puml): just-in-time при входе, проекция
// утверждений провайдера.
package profiles

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/identity/domain"
	"alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// Repository — профили (исходящий порт; реализация —
// internal/identity/adapter/repo.ProfileRepo).
type Repository interface {
	// Upsert создаёт профиль либо обновляет почту, её подтверждение и
	// имя существующего (UPSERT по user_id, 10g/03, idempotencyRule) и
	// возвращает сохранённый профиль; created — создан этим вызовом.
	// Профиль другой организации — domain.ErrProfileTenantMismatch.
	Upsert(ctx context.Context, tx pgx.Tx, p domain.Profile) (domain.Profile, bool, error)
	// Anonymize обезличивает профиль userID организации контекста в
	// момент at; нет профиля или он уже обезличен — без изменений.
	Anonymize(ctx context.Context, tx pgx.Tx, userID uuid.UUID, at time.Time) error
}

// Service — профили.
type Service struct {
	pool  *pg.Pool
	repo  Repository
	clock clock.Clock
}

// New возвращает сервис.
func New(pool *pg.Pool, repo Repository, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, clock: clk}
}

// ResolveSubject — port.Identity.
func (s *Service) ResolveSubject(ctx context.Context, req port.ResolveSubjectRequest) (port.ResolveSubjectResponse, error) {
	p, err := domain.ToProfile(domain.Claims{
		Subject: req.IdpSubjectID, Email: req.Email, EmailVerified: req.EmailVerified,
		GivenName: req.GivenName, FamilyName: req.FamilyName,
	}, req.TenantID, s.clock.Now())
	if err != nil {
		return port.ResolveSubjectResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/idp_subject_id", Detail: "sub — не идентификатор учётной записи", Code: "invalid-format",
		})
	}
	if req.TenantID == uuid.Nil {
		// Профилю нужна организация (10g/07: tenant_id NOT NULL, RLS):
		// пользователь без неё получает проекцию утверждений.
		return port.ResolveSubjectResponse{Profile: info(p, req.IdpAlias)}, nil
	}
	var (
		saved   domain.Profile
		created bool
	)
	err = s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		saved, created, err = s.repo.Upsert(ctx, tx, p)
		return err
	})
	if errors.Is(err, domain.ErrProfileTenantMismatch) {
		return port.ResolveSubjectResponse{}, apperr.Wrap(apperr.Conflict, err)
	}
	if err != nil {
		return port.ResolveSubjectResponse{}, fmt.Errorf("identity: профиль: %w", err)
	}
	return port.ResolveSubjectResponse{Profile: info(saved, req.IdpAlias), TenantID: req.TenantID, Created: created}, nil
}

// Anonymize — обезличивание профиля исключённого участника userID
// организации tenantID (10g/07, anonymizeRule; R0.4.8): почта и имя
// затираются одним запросом, идентификатор остаётся — на него ссылается
// журнал аудита. Повторный вызов ничего не меняет; обезличенный профиль
// при входе из утверждений не восстанавливается (Upsert).
func (s *Service) Anonymize(ctx context.Context, tenantID, userID uuid.UUID) error {
	return s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		return s.repo.Anonymize(ctx, tx, userID, s.clock.Now())
	})
}

func info(p domain.Profile, alias string) port.ProfileInfo {
	return port.ProfileInfo{
		UserID: p.UserID, IdpSubjectID: p.IdPSubjectID, Email: p.Email, DisplayName: p.DisplayName,
		EmailVerified: p.EmailVerified, CreatedAt: p.CreatedAt, IdpAlias: alias,
	}
}
