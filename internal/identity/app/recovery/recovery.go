// Package recovery — восстановление доступа средствами провайдера
// идентификации (FR-6, US-104; C4 L4 10g/04-idp-admin-client.puml,
// TriggerPasswordReset): платформа инициирует процедуру, письмо со ссылкой
// отправляет Keycloak, новый пароль пользователь вводит на его странице
// (NFR-SEC-4: пароль через платформу не проходит).
package recovery

import (
	"context"
	"errors"
	"log/slog"
	"net/mail"
	"strings"
	"time"

	"alveola/internal/identity/domain"
	"alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
)

// Provisioner — административный API провайдера (исходящий порт;
// реализация — internal/identity/adapter/idp.KeycloakAdmin).
type Provisioner interface {
	// FindByEmail — учётная запись с адресом email (точное совпадение);
	// domain.ErrAccountNotFound — её нет.
	FindByEmail(ctx context.Context, email string) (domain.Account, error)
	// ExecuteActionsEmail просит провайдера отправить письмо с действиями
	// actions; ссылка действует lifespan, после действий браузер уходит на
	// redirectURI клиента clientID.
	ExecuteActionsEmail(ctx context.Context, id string, actions []string, lifespan time.Duration, clientID, redirectURI string) error
}

// ActionUpdatePassword — обязательное действие Keycloak «сменить пароль».
const ActionUpdatePassword = "UPDATE_PASSWORD"

// LinkLifespan — срок ссылки из письма: достаточно, чтобы дойти до почты,
// и мало для перехвата из ящика спустя сутки.
const LinkLifespan = 30 * time.Minute

// queueSize — запросов в очереди обработки. Переполнение — запрос
// отбрасывается с записью в журнал, ответ клиенту тот же: очередь не
// растёт без предела при потоке запросов (предел частоты анонимных путей
// — middleware ограничения частоты Gateway).
const queueSize = 256

// Service — восстановление доступа.
type Service struct {
	idp         Provisioner
	clientID    string
	redirectURI string
	logger      *slog.Logger
	queue       chan string
}

// New возвращает сервис. clientID, redirectURI — куда провайдер вернёт
// пользователя после смены пароля (вход веб-клиента).
func New(idp Provisioner, clientID, redirectURI string, logger *slog.Logger) *Service {
	return &Service{idp: idp, clientID: clientID, redirectURI: redirectURI, logger: logger, queue: make(chan string, queueSize)}
}

var errQueueFull = errors.New("identity: очередь восстановления доступа переполнена")

// RequestPasswordReset — port.Identity. Запрос только ставится в
// очередь: поиск учётной записи и отправка письма выполняются в Run.
// Поэтому ответ и время ответа одинаковы для существующего и
// несуществующего адреса (FR-6) — разница между «нашли и отправили
// письмо» и «не нашли» в сотни миллисекунд иначе выдала бы наличие
// учётной записи.
func (s *Service) RequestPasswordReset(_ context.Context, req port.RequestPasswordResetRequest) (port.RequestPasswordResetResponse, error) {
	email := strings.TrimSpace(req.Email)
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email {
		return port.RequestPasswordResetResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/email", Detail: "неверный адрес электронной почты", Code: "invalid-format",
		})
	}
	select {
	case s.queue <- strings.ToLower(email):
	default:
		s.logger.Warn("запрос восстановления доступа отброшен", "err", errQueueFull)
	}
	return port.RequestPasswordResetResponse{}, nil
}

// Run обрабатывает очередь до отмены ctx. Отказ провайдера по одному
// запросу пишется в журнал и не повторяется: пользователь повторит запрос
// сам, а ответ ему уже дан.
func (s *Service) Run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case email := <-s.queue:
			s.process(ctx, email)
		}
	}
}

// process — поиск учётной записи и письмо. Адрес в журнал не пишется:
// персональные данные (10g/01, Interceptors).
func (s *Service) process(ctx context.Context, email string) {
	acc, err := s.idp.FindByEmail(ctx, email)
	if errors.Is(err, domain.ErrAccountNotFound) {
		return
	}
	if err != nil {
		s.logger.WarnContext(ctx, "восстановление доступа: учётная запись не найдена из-за ошибки провайдера", "err", err)
		return
	}
	if !acc.Enabled {
		// Отключённой учётной записи (исключённый участник) ссылка не
		// поможет войти — письмо не отправляется.
		return
	}
	if err := s.idp.ExecuteActionsEmail(ctx, acc.ID, []string{ActionUpdatePassword}, LinkLifespan, s.clientID, s.redirectURI); err != nil {
		s.logger.WarnContext(ctx, "восстановление доступа: письмо не отправлено", "err", err)
	}
}
