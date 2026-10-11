package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/adapter/repo/models"
	"alveola/internal/device/identity/app"
	"alveola/internal/device/identity/app/binding"
	"alveola/internal/device/identity/domain"
	"alveola/internal/platform/pg"
)

var (
	_ binding.Repository = DeviceRepo{}
	_ app.Repository     = DeviceRepo{}
)

// FindClaim — binding.Repository: непривязанное устройство с серийным
// номером serial и имитовставка его кода. Роль alveola_binder (И-1)
// видит только непривязанные устройства и устройства организации
// контекста; условие tenant_id IS NULL отсекает вторые. Строки
// блокируются до конца транзакции: две одновременные привязки одного
// устройства выполняются по очереди, и вторая его уже не находит.
func (DeviceRepo) FindClaim(ctx context.Context, tx pgx.Tx, serial string) (domain.Claim, error) {
	var c domain.Claim
	err := tx.QueryRow(ctx, `
		SELECT d.device_id, c.claim_code_hmac
		FROM devices.devices d
		JOIN devices.device_claims c ON c.device_id = d.device_id
		WHERE d.serial_number = $1 AND d.tenant_id IS NULL AND d.status IN ('PROVISIONED', 'UNBOUND')
		FOR UPDATE OF d, c`, serial).Scan(&c.DeviceID, &c.CodeMAC)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Claim{}, domain.ErrDeviceNotFound
	}
	if err != nil {
		return domain.Claim{}, fmt.Errorf("devices.devices: поиск по серийному номеру: %w", err)
	}
	return c, nil
}

// Bind — binding.Repository: организация, копия её статуса, срок
// хранения, помещение, момент привязки и номер привязки + 1. Новая
// строка обязана пройти WITH CHECK политики binder_bind — организация
// только из контекста транзакции.
func (DeviceRepo) Bind(ctx context.Context, tx pgx.Tx, b domain.Binding) (int64, error) {
	var generation int64
	err := tx.QueryRow(ctx, `
		UPDATE devices.devices
		SET tenant_id = $2, status = 'BOUND', tenant_status = $3, retention_days = $4,
		    room = NULLIF($5, ''), bound_at = $6, binding_generation = binding_generation + 1
		WHERE device_id = $1 AND tenant_id IS NULL
		RETURNING binding_generation`,
		b.DeviceID, b.TenantID, string(b.TenantStatus), b.RetentionDays, b.Room, b.BoundAt.UTC()).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.ErrDeviceNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("devices.devices: привязка: %w", err)
	}
	return generation, nil
}

// ConsumeClaim — binding.Repository: код погашен (одноразовость, FR-14b),
// счётчик неуспешных попыток и блокировка сброшены.
func (DeviceRepo) ConsumeClaim(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `
		UPDATE devices.device_claims SET claim_code_hmac = NULL, failed_attempts = 0, locked_until = NULL
		WHERE device_id = $1`, deviceID); err != nil {
		return fmt.Errorf("devices.device_claims: погашение кода: %w", err)
	}
	return nil
}

// Get — устройство организации контекста (рабочая роль, общая политика):
// чужое и несуществующее — domain.ErrDeviceNotFound.
func (DeviceRepo) Get(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Device, error) {
	row, err := models.Devices.Query(models.SelectWhere.Devices.DeviceID.EQ(id)).One(ctx, pg.Bob(tx))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Device{}, domain.ErrDeviceNotFound
	}
	if err != nil {
		return domain.Device{}, fmt.Errorf("devices.devices: чтение: %w", err)
	}
	return device(row), nil
}

// List — app.Repository: устройства организации контекста с
// идентификатором больше f.After в порядке идентификаторов, не больше
// f.Limit. Фильтр площадок: перечень пуст — все; иначе устройства этих
// площадок и, если f.IncludeUnassigned, нераспределённые. SQL-строкой:
// условие собирается из фильтра и видно на ревью целиком.
func (DeviceRepo) List(ctx context.Context, tx pgx.Tx, f app.ListFilter) ([]domain.Device, error) {
	args := []any{f.After}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	where := ""
	if len(f.SiteIDs) > 0 {
		conds := []string{"site_id = ANY(" + arg(f.SiteIDs) + ")"}
		if f.IncludeUnassigned {
			conds = append(conds, "site_id IS NULL")
		}
		where = " AND (" + strings.Join(conds, " OR ") + ")"
	}
	rows, err := tx.Query(ctx, `
		SELECT device_id, tenant_id, site_id, serial_number, room, status, tenant_status,
		       requested_telemetry_interval_sec, reported_telemetry_interval_sec, binding_generation,
		       retention_days, provisioned_at, bound_at, unbound_at
		FROM devices.devices
		WHERE device_id > $1`+where+`
		ORDER BY device_id
		LIMIT `+arg(f.Limit), args...)
	if err != nil {
		return nil, fmt.Errorf("devices.devices: перечень: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Device, error) {
		var m models.Device
		if err := r.Scan(&m.DeviceID, &m.TenantID, &m.SiteID, &m.SerialNumber, &m.Room, &m.Status, &m.TenantStatus,
			&m.RequestedTelemetryIntervalSec, &m.ReportedTelemetryIntervalSec, &m.BindingGeneration,
			&m.RetentionDays, &m.ProvisionedAt, &m.BoundAt, &m.UnboundAt); err != nil {
			return domain.Device{}, err
		}
		return device(&m), nil
	})
	if err != nil {
		return nil, fmt.Errorf("devices.devices: перечень: %w", err)
	}
	return list, nil
}

// device — строка devices.devices в доменном типе.
func device(m *models.Device) domain.Device {
	return domain.Device{
		ID:                            m.DeviceID,
		TenantID:                      m.TenantID.V,
		SiteID:                        m.SiteID.V,
		Serial:                        m.SerialNumber,
		Room:                          m.Room.V,
		Status:                        domain.Status(m.Status),
		TenantStatus:                  domain.TenantStatus(m.TenantStatus.V),
		RequestedTelemetryIntervalSec: m.RequestedTelemetryIntervalSec,
		ReportedTelemetryIntervalSec:  m.ReportedTelemetryIntervalSec.V,
		BindingGeneration:             m.BindingGeneration,
		RetentionDays:                 m.RetentionDays.V,
		ProvisionedAt:                 m.ProvisionedAt.UTC(),
		BoundAt:                       nullTime(m.BoundAt),
		UnboundAt:                     nullTime(m.UnboundAt),
	}
}

func nullTime(t sql.Null[time.Time]) time.Time {
	if !t.Valid {
		return time.Time{}
	}
	return t.V.UTC()
}

// Unbind — binding.Repository: отвязка функцией devices.unbind (И-2;
// транзакция — под ролью alveola_platform_admin, которой выдано только
// выполнение функции) и перевыпуск кода с имитовставкой codeMAC.
// Возвращает строку устройства ДО отвязки; устройства нет, оно не
// привязано или привязано к другой организации — domain.ErrDeviceNotFound.
func (DeviceRepo) Unbind(ctx context.Context, tx pgx.Tx, deviceID, tenantID uuid.UUID, codeMAC []byte, at time.Time) (domain.Device, error) {
	var m models.Device
	err := tx.QueryRow(ctx, `
		SELECT device_id, tenant_id, site_id, serial_number, room, status, tenant_status,
		       requested_telemetry_interval_sec, reported_telemetry_interval_sec, binding_generation,
		       retention_days, provisioned_at, bound_at, unbound_at
		FROM devices.unbind($1, $2, $3, $4)`, deviceID, tenantID, codeMAC, at.UTC()).
		Scan(&m.DeviceID, &m.TenantID, &m.SiteID, &m.SerialNumber, &m.Room, &m.Status, &m.TenantStatus,
			&m.RequestedTelemetryIntervalSec, &m.ReportedTelemetryIntervalSec, &m.BindingGeneration,
			&m.RetentionDays, &m.ProvisionedAt, &m.BoundAt, &m.UnboundAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Device{}, domain.ErrDeviceNotFound
	}
	if err != nil {
		return domain.Device{}, fmt.Errorf("devices.unbind: %w", err)
	}
	return device(&m), nil
}

// Block — binding.Repository: блокировка скомпрометированного устройства
// функцией devices.block (И-2; роль alveola_platform_admin, контекст —
// организация события; R1.6.2). Возвращает строку ДО блокировки;
// устройства нет, оно не привязано или привязано не к tenantID —
// domain.ErrDeviceNotFound.
func (DeviceRepo) Block(ctx context.Context, tx pgx.Tx, deviceID, tenantID uuid.UUID, at time.Time) (domain.Device, error) {
	var m models.Device
	err := tx.QueryRow(ctx, `
		SELECT device_id, tenant_id, site_id, serial_number, room, status, tenant_status,
		       requested_telemetry_interval_sec, reported_telemetry_interval_sec, binding_generation,
		       retention_days, provisioned_at, bound_at, unbound_at
		FROM devices.block($1, $2, $3)`, deviceID, tenantID, at.UTC()).
		Scan(&m.DeviceID, &m.TenantID, &m.SiteID, &m.SerialNumber, &m.Room, &m.Status, &m.TenantStatus,
			&m.RequestedTelemetryIntervalSec, &m.ReportedTelemetryIntervalSec, &m.BindingGeneration,
			&m.RetentionDays, &m.ProvisionedAt, &m.BoundAt, &m.UnboundAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Device{}, domain.ErrDeviceNotFound
	}
	if err != nil {
		return domain.Device{}, fmt.Errorf("devices.block: %w", err)
	}
	return device(&m), nil
}

// Rebind — binding.Repository: принудительная перепривязка функцией
// devices.rebind (И-2; роль alveola_platform_admin, контекст — целевая
// организация) с копией статуса и сроком хранения целевой организации и
// новым кодом. Возвращает строку ДО перепривязки; устройства нет, оно не
// привязано или привязано не к организации from — domain.ErrDeviceNotFound.
func (DeviceRepo) Rebind(ctx context.Context, tx pgx.Tx, r binding.Rebinding) (domain.Device, error) {
	var m models.Device
	err := tx.QueryRow(ctx, `
		SELECT device_id, tenant_id, site_id, serial_number, room, status, tenant_status,
		       requested_telemetry_interval_sec, reported_telemetry_interval_sec, binding_generation,
		       retention_days, provisioned_at, bound_at, unbound_at
		FROM devices.rebind($1, $2, $3, $4, $5, $6, $7)`, r.DeviceID, r.From, r.To, string(r.TenantStatus),
		r.RetentionDays, r.CodeMAC, r.At.UTC()).
		Scan(&m.DeviceID, &m.TenantID, &m.SiteID, &m.SerialNumber, &m.Room, &m.Status, &m.TenantStatus,
			&m.RequestedTelemetryIntervalSec, &m.ReportedTelemetryIntervalSec, &m.BindingGeneration,
			&m.RetentionDays, &m.ProvisionedAt, &m.BoundAt, &m.UnboundAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Device{}, domain.ErrDeviceNotFound
	}
	if err != nil {
		return domain.Device{}, fmt.Errorf("devices.rebind: %w", err)
	}
	return device(&m), nil
}

// ReissueClaim — binding.Repository: новый код непривязанного устройства
// (ResetClaimCode), счёт неуспешных попыток и блокировка сняты. Роль
// alveola_binder (И-1) без контекста организации видит только
// непривязанные устройства; привязанное и несуществующее —
// domain.ErrDeviceNotFound.
func (DeviceRepo) ReissueClaim(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, codeMAC []byte, at time.Time) error {
	tag, err := tx.Exec(ctx, `
		UPDATE devices.device_claims c
		SET claim_code_hmac = $2, failed_attempts = 0, locked_until = NULL, rotated_at = $3
		WHERE c.device_id = $1
		  AND EXISTS (SELECT 1 FROM devices.devices d WHERE d.device_id = $1 AND d.tenant_id IS NULL)`,
		deviceID, codeMAC, at.UTC())
	if err != nil {
		return fmt.Errorf("devices.device_claims: перевыпуск кода: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrDeviceNotFound
	}
	return nil
}
