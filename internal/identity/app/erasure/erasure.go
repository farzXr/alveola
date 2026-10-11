// Package erasure — удаление учётных записей и профилей организации
// (identity.proto, DeleteByTenant; FR-47; R1.5.3; C4 L4 10k/07,
// deletionOrder, шаг «учётные записи у поставщика идентичности»).
package erasure

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/identity/domain"
	"alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/pg"
)

// Accounts — учётные записи у поставщика идентичности
// (adapter/idp.KeycloakAdmin).
type Accounts interface {
	// FindByTenant — учётные записи с атрибутом tenant_id организации.
	FindByTenant(ctx context.Context, tenantID uuid.UUID) ([]domain.Account, error)
	// DeleteUser удаляет учётную запись; её нет — не ошибка.
	DeleteUser(ctx context.Context, id string) error
}

// Repository — профили (adapter/repo.ProfileRepo).
type Repository interface {
	// UserIDs — пользователи с профилем в организации контекста.
	UserIDs(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error)
	// DeleteTenant удаляет профили организации контекста (роль
	// alveola_data_eraser, И-13) и возвращает их число.
	DeleteTenant(ctx context.Context, tx pgx.Tx) (int64, error)
}

// Service — удаление учётных записей и профилей.
type Service struct {
	pool     *pg.Pool
	repo     Repository
	accounts Accounts
}

// New собирает сервис; accounts — nil, если административный API
// поставщика не подключён (служебные подкоманды): DeleteByTenant —
// apperr.Unavailable.
func New(pool *pg.Pool, repo Repository, accounts Accounts) *Service {
	return &Service{pool: pool, repo: repo, accounts: accounts}
}

var errNoAccounts = errors.New("identity: административный API поставщика идентичности не подключён")

// DeleteByTenant — port.Identity. Учётные записи удаляются, а не
// обезличиваются: учётная запись создана для работы в организации
// (атрибут tenant_id), и вне её у пользователя данных платформы нет
// (identity.proto, DeleteByTenant). Охват — объединение учётных записей с
// атрибутом организации и пользователей с профилем в ней: участник,
// принявший приглашение и ни разу не вошедший после этого, профиля ещё не
// имеет, а учётная запись с атрибутом у него есть. Сначала — учётные
// записи, потом профили: повтор после отказа находит пользователей по
// профилям, а профиль без учётной записи вреда не несёт. Идемпотентно.
func (s *Service) DeleteByTenant(ctx context.Context, req port.DeleteByTenantRequest) (port.DeleteByTenantResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.DeleteByTenantResponse{}, apperr.New(apperr.Invalid, "identity: не задана организация")
	}
	if s.accounts == nil {
		return port.DeleteByTenantResponse{}, apperr.Wrap(apperr.Unavailable, errNoAccounts)
	}
	var users []uuid.UUID
	if err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		users, err = s.repo.UserIDs(ctx, tx)
		return err
	}); err != nil {
		return port.DeleteByTenantResponse{}, fmt.Errorf("identity: профили организации: %w", err)
	}
	accounts, err := s.accounts.FindByTenant(ctx, req.TenantID)
	if err != nil {
		return port.DeleteByTenantResponse{}, fmt.Errorf("identity: учётные записи организации: %w", err)
	}
	ids := map[string]bool{}
	for _, a := range accounts {
		ids[a.ID] = true
	}
	for _, u := range users {
		ids[u.String()] = true
	}
	var out port.DeleteByTenantResponse
	for id := range ids {
		if err := s.accounts.DeleteUser(ctx, id); err != nil {
			return out, fmt.Errorf("identity: удаление учётной записи %s: %w", id, err)
		}
		out.DeletedIdpUsers++
	}
	// И-13 tenant-isolation.md: удаление данных организации по заявке.
	err = s.pool.InSystemTenantTx(ctx, pg.RoleDataEraser, req.TenantID, func(tx pgx.Tx) error {
		n, err := s.repo.DeleteTenant(ctx, tx)
		out.DeletedProfiles = int32(n) // #nosec G115 -- профилей организации — единицы и десятки
		return err
	})
	if err != nil {
		return out, fmt.Errorf("identity: удаление профилей организации: %w", err)
	}
	return out, nil
}
