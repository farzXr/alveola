// Package system — доставка системных уведомлений: уведомлений, не
// связанных с тревогой, адресату, заданному в самом запросе
// (06-data-contracts.md, раздел 3.7; notifications.proto,
// SendSystemNotification; C4 L4 10d/01 — второй вход Event Consumer).
//
// Объём R0.4.7 — письмо-приглашение (FR-7) по электронной почте. Путь
// тот же, что у оповещения о тревоге в скелете (delivery): запись
// журнала, отправка, отметка; очередь с повторами — R0.8.
package system

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// Deliveries — журнал доставки (реализация —
// internal/notification/adapter/repo). Методы работают в транзакции с
// контекстом организации.
type Deliveries interface {
	// Get — запись по delivery_id; domain.ErrDeliveryNotFound.
	Get(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Delivery, error)
	// Record вставляет запись либо обновляет её по delivery_id.
	Record(ctx context.Context, tx pgx.Tx, d domain.Delivery) error
}

// Task — задание отправки системного уведомления.
type Task struct {
	// DeliveryID — запись журнала; из него выводится Message-ID, одинаковый
	// при повторной отправке.
	DeliveryID   uuid.UUID
	Notification domain.SystemNotification
}

// Sender — канал доставки системных уведомлений (email-адаптер).
// Отказы — *delivery.SendError с причиной для журнала.
type Sender interface {
	SendSystem(ctx context.Context, t Task) (delivery.Receipt, error)
}

// Service — доставка системных уведомлений.
type Service struct {
	pool       *pg.Pool
	deliveries Deliveries
	email      Sender
	clock      clock.Clock
	logger     *slog.Logger
}

// New собирает сервис.
func New(pool *pg.Pool, deliveries Deliveries, email Sender, clk clock.Clock, logger *slog.Logger) *Service {
	return &Service{pool: pool, deliveries: deliveries, email: email, clock: clk, logger: logger}
}

// ErrUnsupportedChannel — канал адресата, которым служба доставки
// системные уведомления пока не отправляет (SMS — R3, push — R0.8).
var ErrUnsupportedChannel = errors.New("notification: канал системного уведомления не поддерживается")

// SendSystem отправляет системное уведомление n.
//
// Идемпотентна по ключу запроса: запись журнала с delivery_id =
// request_id и окончательным состоянием означает, что уведомление уже
// обработано, и повтор события второго письма не даёт. Порядок —
// «записать, отправить, отметить», как у оповещения о тревоге
// (delivery.Service.DispatchAlert): SMTP в транзакцию PostgreSQL не
// входит, повтор после падения уходит с тем же Message-ID.
//
// Ошибка — транзиентный отказ (релей недоступен): шина повторит
// событие. Окончательный отказ (5xx) отмечается в журнале, и метод
// возвращает nil.
func (s *Service) SendSystem(ctx context.Context, n domain.SystemNotification) error {
	if n.Channel != domain.ChannelEmail {
		return fmt.Errorf("%w: %s", ErrUnsupportedChannel, n.Channel)
	}
	masked := domain.MaskEmail(n.Address)
	var (
		d    domain.Delivery
		done bool
	)
	err := s.pool.InTenantTx(ctx, n.TenantID, func(tx pgx.Tx) error {
		existing, err := s.deliveries.Get(ctx, tx, n.RequestID)
		switch {
		case err == nil:
			d, done = existing, existing.Status.Final()
			return nil
		case errors.Is(err, domain.ErrDeliveryNotFound):
			d = domain.NewSystemDelivery(n, masked)
			return s.deliveries.Record(ctx, tx, d)
		default:
			return err
		}
	})
	if err != nil {
		return fmt.Errorf("notification: журнал доставки: %w", err)
	}
	if done {
		return nil
	}

	receipt, sendErr := s.email.SendSystem(ctx, Task{DeliveryID: d.ID, Notification: n})
	permanent := false
	if sendErr != nil {
		reason := "ошибка отправки"
		var se *delivery.SendError
		if errors.As(sendErr, &se) {
			reason, permanent = se.Reason, se.Permanent
		}
		d.AttemptFailed(reason, permanent)
	} else {
		d.Sent(s.clock.Now(), receipt.ProviderMessageID)
	}
	if err := s.pool.InTenantTx(ctx, n.TenantID, func(tx pgx.Tx) error {
		return s.deliveries.Record(ctx, tx, d)
	}); err != nil {
		return errors.Join(sendErr, fmt.Errorf("notification: отметка доставки: %w", err))
	}

	attrs := []any{"template", n.Template, "delivery_id", d.ID, "attempt", d.Attempt}
	switch {
	case sendErr == nil:
		s.logger.InfoContext(ctx, "системное уведомление отправлено", attrs...)
		return nil
	case permanent:
		s.logger.ErrorContext(ctx, "системное уведомление отвергнуто релеем окончательно",
			append(attrs, "reason", d.FailureReason)...)
		return nil
	default:
		return fmt.Errorf("notification: отправка системного уведомления: %w", sendErr)
	}
}
