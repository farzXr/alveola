// Package system — доставка системных уведомлений: уведомлений, не
// связанных с тревогой, адресату, заданному в самом запросе
// (06-data-contracts.md, раздел 3.7; notifications.proto,
// SendSystemNotification; C4 L4 10d/01 — второй вход Event Consumer).
//
// Объём R0.4.7 — письмо-приглашение (FR-7) по электронной почте; R1.6.5
// — письмо владельцам о достижении 80 % предела тарифа (QUOTA_WARNING).
// Путь тот же, что у оповещения о тревоге в скелете (delivery): запись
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
	tenantport "alveola/internal/tenant/port"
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

// Tenants — участники и карточка организации (порт модуля tenant):
// адресаты уведомлений владельцам (R1.6.5).
type Tenants interface {
	ListMembers(ctx context.Context, req tenantport.ListMembersRequest) (tenantport.ListMembersResponse, error)
	GetTenant(ctx context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error)
}

// Service — доставка системных уведомлений.
type Service struct {
	pool       *pg.Pool
	deliveries Deliveries
	email      Sender
	clock      clock.Clock
	logger     *slog.Logger
	tenants    Tenants
}

// New собирает сервис.
func New(pool *pg.Pool, deliveries Deliveries, email Sender, clk clock.Clock, logger *slog.Logger) *Service {
	return &Service{pool: pool, deliveries: deliveries, email: email, clock: clk, logger: logger}
}

// SetTenants подключает порт модуля tenant: без него уведомления
// владельцам (QUOTA_WARNING) отправлять некому (R1.6.5).
func (s *Service) SetTenants(t Tenants) { s.tenants = t }

// errNoTenants — порт модуля tenant не подключён (SetTenants).
var errNoTenants = errors.New("notification: порт модуля tenant не подключён")

// quotaNamespace — пространство имён ключей идемпотентности писем о
// пороге: ключ — UUIDv5 от события и владельца, одинаковый при повторе
// события (одно письмо каждому владельцу на одно пересечение порога).
var quotaNamespace = uuid.MustParse("0192f0c8-6a1e-7c65-9b00-516b0a1c6510")

// SendQuotaWarning — письмо каждому активному владельцу организации о
// достижении 80 % предела тарифа (FR-12; 14-pricing-model.md, раздел 4;
// событие usage.threshold.reached eventID, R1.6.5). Адрес — адрес учётной
// записи владельца из перечня участников (гарантированный канал, Р-6);
// предпочтения каналов и окно «Не беспокоить» к системным уведомлениям
// не применяются (06, раздел 3.7). Ключ идемпотентности письма — от
// события и владельца: повтор события второго письма не даёт. Ошибка
// (перечень участников, релей) — шина повторит событие; уже отправленные
// письма при повторе не повторяются.
func (s *Service) SendQuotaWarning(ctx context.Context, eventID uuid.UUID, ev tenantport.UsageThresholdReached) error {
	if s.tenants == nil {
		return errNoTenants
	}
	t, err := s.tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: ev.TenantID})
	if err != nil {
		return fmt.Errorf("notification: организация письма о пороге: %w", err)
	}
	var owners []tenantport.MembershipInfo
	for cursor := ""; ; {
		resp, err := s.tenants.ListMembers(ctx, tenantport.ListMembersRequest{TenantID: ev.TenantID, Cursor: cursor, Limit: 200})
		if err != nil {
			return fmt.Errorf("notification: владельцы организации: %w", err)
		}
		for _, m := range resp.Members {
			if m.Role == tenantport.RoleOwner && m.Status == tenantport.MemberStatusActive && m.Email != "" {
				owners = append(owners, m)
			}
		}
		if resp.NextCursor == "" {
			break
		}
		cursor = resp.NextCursor
	}
	device := uuid.Nil
	if ev.DeviceID != nil {
		device = *ev.DeviceID
	}
	var errs []error
	for _, o := range owners {
		n := domain.SystemNotification{
			RequestID: uuid.NewSHA1(quotaNamespace, append(eventID[:], o.UserID[:]...)), TenantID: ev.TenantID,
			Template: domain.TemplateQuotaWarning, Channel: domain.ChannelEmail, Address: o.Email,
			OrganizationName: t.Tenant.Name, Resource: ev.Resource, Current: ev.Current, Limit: ev.Limit, DeviceID: device,
		}
		if err := s.SendSystem(ctx, n); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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
