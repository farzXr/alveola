// Package delivery — доставка оповещения о тревоге (C4 L4
// 10d/07-delivery-workers.puml, 10d/12-delivery-log-writer.puml: порты
// журнала и отправителя объявлены здесь, в пакете-потребителе).
//
// Объём R0.3.6 — тонкий срез пути 10d (README «Путь оповещения»):
// адресат один — адрес из конфигурации (smtp.alert_recipient), канал один
// — электронная почта, очереди нет: письмо отправляет обработчик события.
// Отбор адресатов по области действия (02), предпочтения и окно «Не
// беспокоить» (03), маршрутизация по каналам и тарифу (04), очередь с
// приоритетом и повторами (06, 11) — задачи R0.8.1–R0.8.6; журнал
// доставки при этом уже целевой.
package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/notification/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// Deliveries — журнал доставки (10d/12: LogWriter и хранилище
// идемпотентности IdempotencyStore 10d/01 в одной таблице — запись
// журнала по паре (тревога, номер повтора) и есть отметка «оповещение
// отправлено»). Методы работают в транзакции вызывающего с контекстом
// организации.
type Deliveries interface {
	// ForDispatch — записи журнала по ключу идемпотентности.
	ForDispatch(ctx context.Context, tx pgx.Tx, key domain.DispatchKey) ([]domain.Delivery, error)
	// Record сохраняет запись: вставка новой либо обновление по
	// delivery_id.
	Record(ctx context.Context, tx pgx.Tx, d domain.Delivery) error
}

// Task — задание отправки одного оповещения одному адресату.
type Task struct {
	// DeliveryID — запись журнала; из него отправитель выводит
	// идентификатор сообщения, одинаковый при повторной отправке.
	DeliveryID uuid.UUID
	// To — адрес получателя.
	To    string
	Alert domain.AlertRef
}

// Receipt — квитанция релея (провайдера) о принятом сообщении.
type Receipt struct {
	// ProviderMessageID — идентификатор сообщения у провайдера (у SMTP —
	// Message-ID письма).
	ProviderMessageID string
}

// Sender — канал доставки (10d/08: email-адаптер реализует delivery.Sender).
type Sender interface {
	Send(ctx context.Context, t Task) (Receipt, error)
}

// SendError — отказ отправки с причиной для журнала. Причина не содержит
// персональных данных: ответ релея нередко повторяет адрес получателя,
// поэтому в журнал идёт код ответа или класс ошибки, а не текст.
type SendError struct {
	// Reason — причина для failure_reason журнала («SMTP 550»).
	Reason string
	// Permanent — повтор не поможет (адрес отвергнут, 5xx SMTP): запись
	// становится окончательной, событие не повторяется.
	Permanent bool
	Err       error
}

func (e *SendError) Error() string { return e.Reason + ": " + e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }

// Service — доставка оповещений о тревогах.
type Service struct {
	pool       *pg.Pool
	deliveries Deliveries
	email      Sender
	recipient  string
	clock      clock.Clock
	logger     *slog.Logger
}

// New собирает сервис. recipient — адрес получателя всех оповещений
// скелета (smtp.alert_recipient); с R0.8.3 адресатов отбирает Recipient
// Selector, и параметр уходит.
func New(pool *pg.Pool, deliveries Deliveries, email Sender, recipient string, clk clock.Clock, logger *slog.Logger) *Service {
	return &Service{pool: pool, deliveries: deliveries, email: email, recipient: recipient, clock: clk, logger: logger}
}

// DispatchAlert отправляет оповещение о тревоге a.
//
// Идемпотентна по паре (alert_id, repeat_index): запись журнала с
// окончательным состоянием (отправлено, подавлено, окончательный отказ)
// означает, что оповещение уже обработано, и повторная доставка события
// второго письма не даёт (10d/01, DispatchKey).
//
// Порядок — «записать, отправить, отметить»: запись QUEUED фиксируется до
// отправки отдельной транзакцией, потому что SMTP в транзакцию PostgreSQL
// не входит. Падение между отправкой и отметкой даёт повторную отправку
// при повторной доставке события — с тем же Message-ID (он выведен из
// delivery_id), по которому почтовые клиенты склеивают дубликаты. Ровно
// одной доставки по SMTP не бывает в принципе; бывает «не менее одной» с
// распознаваемым повтором.
//
// Ошибка — транзиентный отказ (релей недоступен, 4xx): шина повторит
// событие с отсрочкой. Окончательный отказ (5xx) отмечается в журнале, и
// метод возвращает nil — повтор тем же адресом бессмыслен.
func (s *Service) DispatchAlert(ctx context.Context, a domain.AlertRef) error {
	masked := domain.MaskEmail(s.recipient)
	var (
		d    domain.Delivery
		done bool
	)
	err := s.pool.InTenantTx(ctx, a.TenantID, func(tx pgx.Tx) error {
		existing, err := s.deliveries.ForDispatch(ctx, tx, a.Key())
		if err != nil {
			return err
		}
		for _, e := range existing {
			if e.Channel == domain.ChannelEmail && e.UserID == uuid.Nil && e.AddressMasked == masked {
				d, done = e, e.Status.Final()
				return nil
			}
		}
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("notification: идентификатор доставки: %w", err)
		}
		d = domain.NewAlertDelivery(id, a, domain.ChannelEmail, masked)
		return s.deliveries.Record(ctx, tx, d)
	})
	if err != nil {
		return fmt.Errorf("notification: журнал доставки: %w", err)
	}
	if done {
		return nil
	}

	receipt, sendErr := s.email.Send(ctx, Task{DeliveryID: d.ID, To: s.recipient, Alert: a})
	permanent := false
	if sendErr != nil {
		reason := "ошибка отправки"
		var se *SendError
		if errors.As(sendErr, &se) {
			reason, permanent = se.Reason, se.Permanent
		}
		d.AttemptFailed(reason, permanent)
	} else {
		d.Sent(s.clock.Now(), receipt.ProviderMessageID)
	}
	if err := s.pool.InTenantTx(ctx, a.TenantID, func(tx pgx.Tx) error {
		return s.deliveries.Record(ctx, tx, d)
	}); err != nil {
		return errors.Join(sendErr, fmt.Errorf("notification: отметка доставки: %w", err))
	}

	attrs := []any{"alert_id", a.AlertID, "delivery_id", d.ID, "repeat_index", a.RepeatIndex, "attempt", d.Attempt}
	switch {
	case sendErr == nil:
		s.logger.InfoContext(ctx, "оповещение о тревоге отправлено", attrs...)
		return nil
	case permanent:
		s.logger.ErrorContext(ctx, "оповещение о тревоге отвергнуто релеем окончательно",
			append(attrs, "reason", d.FailureReason)...)
		return nil
	default:
		return fmt.Errorf("notification: отправка оповещения: %w", sendErr)
	}
}
