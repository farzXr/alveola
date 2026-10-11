// Package offboarding — действия у провайдера идентификации и с профилем
// при исключении участника организации (C4 L4 10e/08, removeFlow, шаг 5;
// 10g/04-idp-admin-client.puml, Provisioner.DisableUser;
// 10g/07-profile-repository.puml, anonymizeRule).
package offboarding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"alveola/internal/identity/domain"
)

// Provisioner — административный API провайдера (реализация —
// internal/identity/adapter/idp.KeycloakAdmin).
type Provisioner interface {
	// DisableUser отключает учётную запись id и завершает её сессии у
	// провайдера; уже отключённая — успех; нет — domain.ErrAccountNotFound.
	DisableUser(ctx context.Context, id string) error
}

// Profiles — обезличивание профиля (internal/identity/app/profiles.Service).
type Profiles interface {
	// Anonymize затирает почту и имя профиля userID организации tenantID;
	// нет профиля либо он уже обезличен — успех.
	Anonymize(ctx context.Context, tenantID, userID uuid.UUID) error
}

// Service — действия при исключении участника.
type Service struct {
	idp      Provisioner
	profiles Profiles
	logger   *slog.Logger
}

// New возвращает сервис.
func New(idp Provisioner, profiles Profiles, logger *slog.Logger) *Service {
	return &Service{idp: idp, profiles: profiles, logger: logger}
}

// MemberRemoved — участник userID исключён из организации tenantID
// (событие tenant.member.changed, REMOVED; FR-49, US-211):
//
//  1. учётная запись отключается у провайдера, её сессии завершаются:
//     исключённый не может войти (identity.proto, DisableUser —
//     отключение, а не удаление: удаляет её сага удаления данных, до
//     которой запись нужна журналу);
//  2. профиль обезличивается (10g/07, anonymizeRule): почта и имя
//     затираются, идентификатор остаётся для журнала аудита.
//
// Оба шага идемпотентны (10g/04, idempotencyRule): повтор события после
// падения между ними безопасен. Учётной записи нет — отключать нечего,
// профиль всё равно обезличивается.
func (s *Service) MemberRemoved(ctx context.Context, tenantID, userID uuid.UUID) error {
	err := s.idp.DisableUser(ctx, userID.String())
	switch {
	case errors.Is(err, domain.ErrAccountNotFound):
		s.logger.WarnContext(ctx, "учётной записи исключённого участника нет у провайдера", "user_id", userID)
	case err != nil:
		return fmt.Errorf("identity: отключение учётной записи: %w", err)
	}
	if err := s.profiles.Anonymize(ctx, tenantID, userID); err != nil {
		return fmt.Errorf("identity: обезличивание профиля: %w", err)
	}
	s.logger.InfoContext(ctx, "учётная запись исключённого участника отключена, профиль обезличен", "user_id", userID)
	return nil
}
