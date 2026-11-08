// Package erasure — удаление учётных записей и профилей организации
// (identity.proto, DeleteByTenant; FR-47; R1.5.3; C4 L4 10k/07,
// deletionOrder, шаг «учётные записи у поставщика идентичности»).
package erasure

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

// Accounts — учётные записи у поставщика идентичности
// (adapter/idp.KeycloakAdmin).
type Accounts interface {
	// FindByTenant — учётные записи с атрибутом tenant_id организации.
	FindByTenant(ctx context.Context, tenantID uuid.UUID) ([]domain.Account, error)
	// DeleteUser удаляет учётную запись; её нет — не ошибка.
	DeleteUser(ctx context.Context, id string) error
	// DeleteIdentityProvider удаляет провайдера организации из
	// управляемого realm (R1.8.3); его нет — не ошибка.
	DeleteIdentityProvider(ctx context.Context, alias string) error
}

// Repository — профили (adapter/repo.ProfileRepo).
type Repository interface {
	// UserIDs — пользователи с профилем в организации контекста.
	UserIDs(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error)
	// DeleteTenant удаляет профили организации контекста (роль
	// alveola_profiles_eraser, И-26) и возвращает их число.
	DeleteTenant(ctx context.Context, tx pgx.Tx) (int64, error)
	// Anonymize затирает почту и имя профиля userID организации контекста
	// (R1.5.5); нет профиля — успех.
	Anonymize(ctx context.Context, tx pgx.Tx, userID uuid.UUID, now time.Time) error
}

// Service — удаление учётных записей и профилей.
type Service struct {
	pool     *pg.Pool
	repo     Repository
	accounts Accounts
	clock    clock.Clock
}

// New собирает сервис; accounts — nil, если административный API
// поставщика не подключён (служебные подкоманды): DeleteByTenant —
// apperr.Unavailable.
func New(pool *pg.Pool, repo Repository, accounts Accounts, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, accounts: accounts, clock: clk}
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
	// Провайдер организации (R1.8.3) — первым: пока он зарегистрирован,
	// вход через него создавал бы учётные записи организации после их
	// удаления.
	if err := s.accounts.DeleteIdentityProvider(ctx, domain.SSOAlias(req.TenantID)); err != nil {
		return port.DeleteByTenantResponse{}, fmt.Errorf("identity: удаление провайдера организации: %w", err)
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
	// И-26 tenant-isolation.md: удаление профилей организации по заявке.
	err = s.pool.InSystemTenantTx(ctx, pg.RoleProfilesEraser, req.TenantID, func(tx pgx.Tx) error {
		n, err := s.repo.DeleteTenant(ctx, tx)
		out.DeletedProfiles = int32(n) // #nosec G115 -- профилей организации — единицы и десятки
		return err
	})
	if err != nil {
		return out, fmt.Errorf("identity: удаление профилей организации: %w", err)
	}
	return out, nil
}

// DeleteUser — port.Identity (FR-48a, R1.5.5). Учётная запись удаляется:
// адрес и имя хранятся в ней, а отключение (исключение участника) их
// оставило бы. Профиль обезличивается, а не удаляется (10g/07,
// anonymizeRule): идентификатор пользователя нужен журналу аудита и
// ссылкам журнала доставки. Сначала учётная запись — повтор после отказа
// идемпотентен.
func (s *Service) DeleteUser(ctx context.Context, req port.DeleteUserRequest) (port.DeleteUserResponse, error) {
	if req.TenantID == uuid.Nil || req.UserID == uuid.Nil {
		return port.DeleteUserResponse{}, apperr.New(apperr.Invalid, "identity: не заданы организация и пользователь")
	}
	if s.accounts == nil {
		return port.DeleteUserResponse{}, apperr.Wrap(apperr.Unavailable, errNoAccounts)
	}
	if err := s.accounts.DeleteUser(ctx, req.UserID.String()); err != nil {
		return port.DeleteUserResponse{}, fmt.Errorf("identity: удаление учётной записи субъекта: %w", err)
	}
	if err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		return s.repo.Anonymize(ctx, tx, req.UserID, s.clock.Now())
	}); err != nil {
		return port.DeleteUserResponse{}, fmt.Errorf("identity: обезличивание профиля субъекта: %w", err)
	}
	return port.DeleteUserResponse{Deleted: true}, nil
}
