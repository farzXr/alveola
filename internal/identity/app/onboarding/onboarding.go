// Package onboarding — действия у провайдера идентификации при
// добавлении участника организации (C4 L4 10g/04-idp-admin-client.puml:
// операции, явно инициируемые платформой и исполняемые провайдером).
package onboarding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"alveola/internal/identity/domain"
)

// AttributeTenantID — атрибут учётной записи, из которого
// преобразователь клиента alveola-bff выпускает утверждение tenant_id
// (deploy/keycloak, R0.4.1). Меняет его только администратор: в
// декларативном профиле области пользователь его не видит.
const AttributeTenantID = "tenant_id"

// Provisioner — административный API провайдера (исходящий порт;
// реализация — internal/identity/adapter/idp.KeycloakAdmin; 10g/04,
// Provisioner). Пароля нет ни в одном методе (NFR-SEC-4).
type Provisioner interface {
	// GetUser — учётная запись id; domain.ErrAccountNotFound — её нет.
	GetUser(ctx context.Context, id string) (domain.Account, error)
	// SetAttribute выставляет атрибут учётной записи.
	SetAttribute(ctx context.Context, id, name, value string) error
	// SendVerifyEmail просит провайдера отправить письмо подтверждения
	// адреса; после перехода по ссылке браузер уходит на redirectURI
	// клиента clientID.
	SendVerifyEmail(ctx context.Context, id, clientID, redirectURI string) error
}

// Service — действия при добавлении участника.
type Service struct {
	idp Provisioner
	// clientID, redirectURI — куда провайдер возвращает пользователя после
	// подтверждения адреса: вход веб-клиента (GET /api/v1/auth/login).
	clientID    string
	redirectURI string
	logger      *slog.Logger
}

// New возвращает сервис.
func New(idp Provisioner, clientID, redirectURI string, logger *slog.Logger) *Service {
	return &Service{idp: idp, clientID: clientID, redirectURI: redirectURI, logger: logger}
}

// MemberAdded — участник userID добавлен в организацию tenantID
// (событие tenant.member.changed, ADDED):
//
//  1. учётной записи выставляется атрибут tenant_id — токены пользователя
//     несут организацию (единственный источник контекста организации,
//     00-conventions.md, раздел 9);
//  2. если адрес не подтверждён — провайдер отправляет письмо
//     подтверждения (FR-5): организация владельца остаётся в
//     PENDING_VERIFICATION до подтверждения.
//
// Повтор события безопасен: атрибут выставляется тем же значением, а
// подтверждённому адресу письмо не отправляется. Учётной записи нет —
// дефект события (повтор не поможет).
func (s *Service) MemberAdded(ctx context.Context, tenantID, userID uuid.UUID) error {
	acc, err := s.idp.GetUser(ctx, userID.String())
	if errors.Is(err, domain.ErrAccountNotFound) {
		return err
	}
	if err != nil {
		return fmt.Errorf("identity: учётная запись участника: %w", err)
	}
	if acc.TenantID != tenantID {
		if err := s.idp.SetAttribute(ctx, acc.ID, AttributeTenantID, tenantID.String()); err != nil {
			return fmt.Errorf("identity: привязка учётной записи к организации: %w", err)
		}
	}
	if !acc.EmailVerified {
		if err := s.idp.SendVerifyEmail(ctx, acc.ID, s.clientID, s.redirectURI); err != nil {
			return fmt.Errorf("identity: письмо подтверждения адреса: %w", err)
		}
		s.logger.InfoContext(ctx, "запрошено письмо подтверждения адреса участника", "user_id", userID)
	}
	return nil
}
