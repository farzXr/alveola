// Package deliverylog — чтение журнала доставки организацией (C4 L4
// 10d/12-delivery-log-writer.puml, LogReader; FR-31, US-608).
//
// Чтение отделено от записи (10d/12: «читает интерфейсный адаптер, пишет
// обработчик доставки»): журнал заполняют доставка оповещений и системных
// уведомлений, здесь — только выдача страницами, новые первыми, с адресом
// по маске (адрес целиком в журнале не хранится вовсе).
package deliverylog

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/notification/domain"
	"alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/pg"
)

// Filter — отбор записей журнала.
type Filter struct {
	// Before — записи старше этой (курсор, uuid.Nil — с начала).
	Before  uuid.UUID
	AlertID uuid.UUID
	UserID  uuid.UUID
	SiteIDs []uuid.UUID
	// IncludeUnassigned — при непустом SiteIDs включать записи без
	// площадки.
	IncludeUnassigned bool
	Limit             int
}

// Reader — чтение журнала (реализация — adapter/repo.Deliveries) в
// транзакции вызывающего с контекстом организации.
type Reader interface {
	List(ctx context.Context, tx pgx.Tx, f Filter) ([]domain.Delivery, error)
	// PurgeTenant удаляет данные организации контекста транзакции в схеме
	// notifications (роль alveola_data_eraser, И-13): журнал доставки,
	// порядок событий тревог, контактные каналы.
	PurgeTenant(ctx context.Context, tx pgx.Tx) (deliveries, channels int64, err error)
}

// Ограничения страницы.
const (
	defaultLimit = 50
	maxLimit     = 200
)

// Service — журнал доставки организации.
type Service struct {
	pool   *pg.Pool
	reader Reader
}

// New собирает сервис.
func New(pool *pg.Pool, reader Reader) *Service { return &Service{pool: pool, reader: reader} }

// GetNotificationLog — port.Notifications. Порядок — новые первыми по
// идентификатору записи (UUIDv7 упорядочен по времени создания): у
// неотправленной записи (QUEUED, SUPPRESSED) момента отправки нет, и
// порядок по sent_at прятал бы их. Курсор — идентификатор последней
// записи страницы; неразбираемый курсор — пустая страница (ответа 400 у
// операции нет).
func (s *Service) GetNotificationLog(ctx context.Context, req port.GetNotificationLogRequest) (port.GetNotificationLogResponse, error) {
	empty := port.GetNotificationLogResponse{Deliveries: []port.NotificationDelivery{}}
	f := Filter{AlertID: req.AlertID, UserID: req.UserID, SiteIDs: req.SiteFilter.SiteIDs,
		IncludeUnassigned: req.SiteFilter.IncludeUnassigned}
	before, ok := cursor(req.Page.Cursor)
	if !ok {
		return empty, nil
	}
	f.Before = before
	limit := int(req.Page.Limit)
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	f.Limit = limit + 1
	var rows []domain.Delivery
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		rows, err = s.reader.List(ctx, tx, f)
		return err
	})
	if err != nil {
		return port.GetNotificationLogResponse{}, err
	}
	out := port.GetNotificationLogResponse{Deliveries: make([]port.NotificationDelivery, 0, min(len(rows), limit))}
	if len(rows) > limit {
		rows = rows[:limit]
		out.Page.NextCursor = rows[limit-1].ID.String()
	}
	for _, d := range rows {
		out.Deliveries = append(out.Deliveries, port.NotificationDelivery{
			DeliveryID: d.ID, TenantID: d.TenantID, AlertID: d.AlertID, SiteID: d.SiteID, UserID: d.UserID,
			Channel: d.Channel, MaskedAddress: d.AddressMasked, Status: d.Status, SuppressionReason: d.SuppressionReason,
			ProviderMessageID: d.ProviderMessageID, FailureReason: d.FailureReason, Attempt: d.Attempt,
			RepeatIndex: d.RepeatIndex, SentAt: d.SentAt, DeliveredAt: d.DeliveredAt, PushProvider: d.PushProvider,
		})
	}
	return out, nil
}

// cursor — запись, после которой продолжается журнал; ok = false — курсор
// не разбирается.
func cursor(s string) (uuid.UUID, bool) {
	if s == "" {
		return uuid.Nil, true
	}
	id, err := uuid.Parse(s)
	return id, err == nil
}

// PurgeTenantData — port.Notifications (FR-47, R1.5.3). Здесь, у журнала
// доставки: записи журнала ссылаются на каналы (внешний ключ), и удалять
// их нужно первыми — одной транзакцией с каналами. Задания очереди
// доставки по удалённым записям завершаются без отправки: исполнитель не
// находит записи (R0.8.2).
func (s *Service) PurgeTenantData(ctx context.Context, req port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.PurgeTenantDataResponse{}, apperr.New(apperr.Invalid, "notifications: не задана организация")
	}
	var out port.PurgeTenantDataResponse
	// И-16 tenant-isolation.md: удаление данных организации по заявке.
	err := s.pool.InSystemTenantTx(ctx, pg.RoleNotificationsEraser, req.TenantID, func(tx pgx.Tx) (err error) {
		out.DeletedDeliveries, out.DeletedChannels, err = s.reader.PurgeTenant(ctx, tx)
		return err
	})
	if err != nil {
		return port.PurgeTenantDataResponse{}, fmt.Errorf("notifications: удаление данных организации: %w", err)
	}
	return out, nil
}
