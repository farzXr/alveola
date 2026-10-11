// Package registry — записи реестра устройств.
//
// Здесь одна СЛУЖЕБНАЯ операция тестового контура — Register:
// устройство заносится в реестр сразу привязанным к организации, без
// кода привязки и без сертификата. Она появилась для сквозного скелета
// (R0.3.4–R0.3.10) и сохраняется после загрузки партии с кодами (R0.5.1,
// app/batch) и привязки по коду (R0.5.2) — для сквозных тестов и
// симулятора, которым код не нужен. Метода в port.DeviceRegistry у неё
// нет и не будет: в контракте DeviceRegistryService её нет, вызывает её
// только подкоманда alveola device register.
package registry

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/domain"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	tenantport "alveola/internal/tenant/port"
)

// Repository — запись устройств (исходящий порт; реализация —
// internal/device/identity/adapter/repo).
type Repository interface {
	// Insert добавляет устройство в транзакции с контекстом его
	// организации; domain.ErrDuplicateSerial — серийный номер занят.
	Insert(ctx context.Context, tx pgx.Tx, d domain.Device) error
	// CountBound — привязанные устройства организации контекста.
	CountBound(ctx context.Context, tx pgx.Tx) (int, error)
}

// Service — служебные записи реестра.
type Service struct {
	pool    *pg.Pool
	repo    Repository
	tenants tenantport.Tenant
	events  msgbus.Publisher
	clock   clock.Clock
}

// New возвращает сервис. tenants — порт модуля tenant: статус
// организации и срок хранения по её тарифу денормализуются в строку
// устройства (И-4, Р-7). events — публикатор исходящей таблицы
// devices.outbox.
func New(pool *pg.Pool, repo Repository, tenants tenantport.Tenant, events msgbus.Publisher, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, tenants: tenants, events: events, clock: clk}
}

// RegisterRequest — параметры служебной регистрации.
type RegisterRequest struct {
	TenantID uuid.UUID
	Serial   string
	// DeviceID — идентификатор устройства; uuid.Nil — присвоить UUIDv7.
	// Задаётся, когда идентификатор уже прошит в тестовое устройство.
	DeviceID uuid.UUID
}

// deviceQuotaLock — ключ консультативной блокировки предела устройств
// организации: старшие 8 байт её идентификатора.
func deviceQuotaLock(tenantID uuid.UUID) int64 {
	return int64(binary.BigEndian.Uint64(tenantID[:8])) // #nosec G115 -- ключ блокировки, переполнение безразлично
}

// Register заносит устройство в реестр привязанным к организации и в той
// же транзакции публикует device.binding.changed (BOUND): потребители
// событий привязки (Monitoring & Rules, Device Runtime, кэш разрешения
// конвейера приёма) узнают об устройстве тем же путём, что при штатной
// привязке.
func (s *Service) Register(ctx context.Context, req RegisterRequest) (domain.Device, error) {
	tenant, err := s.tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: req.TenantID})
	if err != nil {
		return domain.Device{}, err
	}
	limits, err := s.tenants.GetPlanLimits(ctx, tenantport.GetPlanLimitsRequest{TenantID: req.TenantID})
	if err != nil {
		return domain.Device{}, err
	}
	id := req.DeviceID
	if id == uuid.Nil {
		if id, err = uuid.NewV7(); err != nil {
			return domain.Device{}, fmt.Errorf("device: идентификатор устройства: %w", err)
		}
	}
	d, err := domain.NewBoundDevice(id, req.Serial, req.TenantID,
		domain.TenantStatus(tenant.Tenant.Status), limits.HistoryRetentionDays, s.clock.Now())
	switch {
	case errors.Is(err, domain.ErrInvalidSerial):
		return domain.Device{}, &apperr.Error{Kind: apperr.Invalid, Err: err, Violations: []apperr.Violation{{
			Pointer: "/serial_number", Detail: "серийный номер не задан", Code: "required",
		}}}
	case errors.Is(err, domain.ErrTenantNotOperational):
		return domain.Device{}, apperr.Wrap(apperr.Conflict, err)
	case err != nil:
		return domain.Device{}, err
	}

	payload, err := json.Marshal(port.DeviceBindingChanged{
		DeviceID:          d.ID,
		ChangeKind:        port.BindingBound,
		CurrentTenantID:   &d.TenantID,
		BindingGeneration: d.BindingGeneration,
		ChangedAt:         msgbus.At(d.BoundAt),
	})
	if err != nil {
		return domain.Device{}, fmt.Errorf("device: тело события: %w", err)
	}
	err = s.pool.InTenantTx(ctx, d.TenantID, func(tx pgx.Tx) error {
		// Предел устройств тарифа (FR-15; пробный период — 5, FR-42):
		// предел отдаёт Tenant Management, число считает владелец
		// устройств (решение Р-11). Консультативная блокировка организации
		// делает «посчитать и добавить» атомарным для параллельных
		// регистраций.
		if err := pg.AdvisoryXactLock(ctx, tx, deviceQuotaLock(d.TenantID)); err != nil {
			return err
		}
		n, err := s.repo.CountBound(ctx, tx)
		if err != nil {
			return err
		}
		if n >= int(limits.DeviceLimit) {
			return domain.ErrDeviceLimit
		}
		if err := s.repo.Insert(ctx, tx, d); err != nil {
			return err
		}
		return s.events.Publish(ctx, tx, msgbus.Event{
			Topic:      port.TopicDeviceBindingChanged,
			Type:       port.EventTypeDeviceBindingChanged,
			TenantID:   d.TenantID,
			Key:        d.ID.String(),
			Payload:    payload,
			OccurredAt: d.BoundAt,
		})
	})
	if errors.Is(err, domain.ErrDuplicateSerial) {
		return domain.Device{}, apperr.Wrap(apperr.Conflict, err)
	}
	if errors.Is(err, domain.ErrDeviceLimit) {
		return domain.Device{}, apperr.Wrap(apperr.QuotaExceeded,
			fmt.Errorf("%w: предел тарифа — %d", err, limits.DeviceLimit))
	}
	if err != nil {
		return domain.Device{}, fmt.Errorf("device: регистрация устройства: %w", err)
	}
	return d, nil
}
