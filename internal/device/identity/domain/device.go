package domain

import (
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Доменные ошибки модуля (00-conventions.md, раздел 8).
var (
	// ErrDeviceNotFound — устройства нет либо оно вне контекста
	// транзакции (FR-51).
	ErrDeviceNotFound = errors.New("device: устройство не найдено")
	// ErrDuplicateSerial — устройство с таким серийным номером уже есть.
	ErrDuplicateSerial = errors.New("device: серийный номер уже зарегистрирован")
	// ErrInvalidSerial — пустой серийный номер.
	ErrInvalidSerial = errors.New("device: серийный номер не задан")
	// ErrTenantNotOperational — организация не может принимать устройства
	// (приостановлена, заблокирована, ожидает удаления).
	ErrTenantNotOperational = errors.New("device: организация не принимает устройства")
)

// Status — состояние устройства; значения —
// alveola.deviceidentity.v1.DeviceStatus без префикса.
type Status string

// Состояния устройства.
const (
	// StatusProvisioned — сертификат выпущен, организация не назначена.
	StatusProvisioned Status = "PROVISIONED"
	StatusBound       Status = "BOUND"
	// StatusUnbound — был привязан, отвязан.
	StatusUnbound Status = "UNBOUND"
	// StatusBlocked — заблокирован платформой.
	StatusBlocked Status = "BLOCKED"
)

// TenantStatus — статус организации, денормализованный в
// devices.devices.tenant_status (tenant-isolation.md, строка И-4).
// Значения — alveola.tenant.v1.TenantStatus без префикса; источник истины
// — модуль tenant, здесь только копия.
type TenantStatus string

// Статусы организации, которые различает разрешение устройства.
// Остальные значения (PENDING_VERIFICATION, SUSPENDED_NONPAYMENT,
// PENDING_DELETION) означают приостановку приёма.
const (
	TenantStatusTrial        TenantStatus = "TRIAL"
	TenantStatusActive       TenantStatus = "ACTIVE"
	TenantStatusBlockedAdmin TenantStatus = "BLOCKED_ADMIN"
)

// Operational сообщает, принимает ли организация показания и устройства.
//
// Решение реализации: приём разрешён на пробном периоде и в штатной
// работе. Комплект называет отказы для приостановки за неоплату и
// административной блокировки (06-data-contracts.md, раздел 3.8); для
// неподтверждённой организации и организации, ожидающей удаления, приём
// тоже закрыт — первая ещё не получила доступ к сервису, вторая от него
// отказалась.
func (s TenantStatus) Operational() bool {
	return s == TenantStatusTrial || s == TenantStatusActive
}

// DefaultTelemetryIntervalSec — штатный интервал передачи показаний
// (06-data-contracts.md, раздел 2.3; FR-18: настраивается в 10–3600 с).
const DefaultTelemetryIntervalSec int32 = 30

// Device — устройство: строка devices.devices (06-data-contracts.md,
// раздел 4.1).
type Device struct {
	ID       uuid.UUID
	TenantID uuid.UUID // uuid.Nil — не привязано
	SiteID   uuid.UUID // uuid.Nil — нераспределено (FR-54)
	Serial   string
	Room     string
	Status   Status
	// TenantStatus — копия статуса организации привязки.
	TenantStatus TenantStatus
	// RequestedTelemetryIntervalSec — запрошенный интервал (FR-19).
	RequestedTelemetryIntervalSec int32
	// BindingGeneration — номер привязки; растёт при каждой смене
	// организации (06, раздел 3.6).
	BindingGeneration int64
	// RetentionDays — срок хранения показаний по тарифу (Р-7).
	RetentionDays int32
	ProvisionedAt time.Time
	BoundAt       time.Time
}

// NewBoundDevice — устройство, сразу привязанное к организации tenantID:
// служебная регистрация тестового контура (R0.3.2), без кода привязки и
// сертификата. Номер привязки — 1: это первая привязка устройства.
func NewBoundDevice(id uuid.UUID, serial string, tenantID uuid.UUID, tenantStatus TenantStatus, retentionDays int32, now time.Time) (Device, error) {
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return Device{}, ErrInvalidSerial
	}
	if !tenantStatus.Operational() {
		return Device{}, ErrTenantNotOperational
	}
	now = now.UTC()
	return Device{
		ID:                            id,
		TenantID:                      tenantID,
		Serial:                        serial,
		Status:                        StatusBound,
		TenantStatus:                  tenantStatus,
		RequestedTelemetryIntervalSec: DefaultTelemetryIntervalSec,
		BindingGeneration:             1,
		RetentionDays:                 retentionDays,
		ProvisionedAt:                 now,
		BoundAt:                       now,
	}, nil
}
