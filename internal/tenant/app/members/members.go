// Package members — участники организации и их роли (C4 L4
// 10e/08-membership-manager.puml). На R0.4.3 — роль участника: источник
// ролей движка авторизации (authz.RoleSource) и область действия для
// отображения (GetEffectiveScope). Приглашение, смена роли, исключение и
// защита последнего Owner — R0.4.7–R0.4.9.
package members

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// Repository — участники организации (исходящий порт; реализация —
// internal/tenant/adapter/repo.MemberRepo).
type Repository interface {
	Get(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (domain.Member, error)
}

// Service — роли участников.
type Service struct {
	pool *pg.Pool
	repo Repository
}

// New возвращает сервис.
func New(pool *pg.Pool, repo Repository) *Service { return &Service{pool: pool, repo: repo} }

// Проверка на этапе компиляции: сервис — источник ролей движка
// авторизации (13a-technology-stack.md, раздел 13: на R0 — те же
// отношения в таблицах, проверка запросом в PostgreSQL).
var _ authz.RoleSource = (*Service)(nil)

// Roles — authz.RoleSource: роль уровня организации пользователя userID
// из tenants.users — источника истины, на каждый запрос (роль из токена
// для решений не читается). Не участник, приглашённый и исключённый —
// ролей нет (Roles{} без ошибки). Ошибка — источник недоступен.
func (s *Service) Roles(ctx context.Context, tenantID, userID uuid.UUID) (authz.Roles, error) {
	role, err := s.activeRole(ctx, tenantID, userID)
	if err != nil {
		return authz.Roles{}, err
	}
	return authz.Roles{Org: authz.OrgRole(role)}, nil
}

// GetEffectiveScope — port.Tenant: роль для отображения (GET /me).
func (s *Service) GetEffectiveScope(ctx context.Context, req port.GetEffectiveScopeRequest) (port.GetEffectiveScopeResponse, error) {
	if req.TenantID == uuid.Nil || req.UserID == uuid.Nil {
		return port.GetEffectiveScopeResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "организация и пользователь обязательны", Code: "required",
		})
	}
	role, err := s.activeRole(ctx, req.TenantID, req.UserID)
	if err != nil {
		return port.GetEffectiveScopeResponse{}, err
	}
	return port.GetEffectiveScopeResponse{Scope: port.EffectiveScope{
		TenantID: req.TenantID, UserID: req.UserID, OrgRole: role, OrgWide: role != "",
	}}, nil
}

// activeRole — роль активного участника; пусто — ролей нет.
func (s *Service) activeRole(ctx context.Context, tenantID, userID uuid.UUID) (domain.OrgRole, error) {
	var role domain.OrgRole
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		m, err := s.repo.Get(ctx, tx, userID)
		if errors.Is(err, domain.ErrMemberNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if m.Status == domain.MemberActive {
			role = m.Role
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("tenant: роль участника: %w", err)
	}
	return role, nil
}
