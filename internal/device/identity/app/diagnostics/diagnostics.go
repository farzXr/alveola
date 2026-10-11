// Package diagnostics — диагностический поиск устройства по серийному
// номеру для консоли поддержки (device_identity.proto FindDeviceBySerial;
// FR-34a, US-704; R1.4.4): состояние устройства, его организация,
// состояние сертификата, блокировка попыток привязки и последние отказы
// обработки показаний. Код привязки в выдаче отсутствует (T-77): его нет
// ни в типах, ни в запросе к базе.
package diagnostics

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/domain"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	tenantport "alveola/internal/tenant/port"
)

// Record — строка поиска: устройство и момент снятия блокировки попыток
// привязки по устройству (devices.device_claims.locked_until).
type Record struct {
	Device           domain.Device
	ClaimLockedUntil time.Time
}

// Repository — поиск устройства функцией devices.find_by_serial (роль
// alveola_platform_admin, строка И-2; реализация —
// internal/device/identity/adapter/repo.DeviceRepo).
type Repository interface {
	// FindBySerial — устройство с серийным номером serial;
	// domain.ErrDeviceNotFound — нет.
	FindBySerial(ctx context.Context, tx pgx.Tx, serial string) (Record, error)
}

// Certificates — состояние сертификата устройства (порт Device
// Provisioning).
type Certificates interface {
	GetCertificateStatus(ctx context.Context, req provisioningport.GetCertificateStatusRequest) (provisioningport.GetCertificateStatusResponse, error)
}

// Failures — отказы обработки сообщений по ключу (platform.failed_messages,
// роль alveola_dlq_reader, И-11; msgbus.FailedMessages).
type Failures interface {
	Recent(ctx context.Context, keys [][]byte, since time.Time, limit int) ([]msgbus.FailureCount, error)
}

// Tenants — название организации (порт Tenant Management).
type Tenants interface {
	GetTenant(ctx context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error)
}

// FailureWindow — за какой срок показываются отказы: срок хранения
// platform.failed_messages (И-7) — старше отказов нет.
const FailureWindow = 14 * 24 * time.Hour

// maxFailureClasses — классов отказов в выдаче: перечень классов закрыт
// (msgbus.FailureClass), больше нет смысла.
const maxFailureClasses = 13

// Result — итог поиска (FindDeviceBySerialResponse).
type Result struct {
	Record
	// TenantName — название организации; пусто — не привязано либо
	// организации нет.
	TenantName string
	// Certificate — последний сертификат; HasCertificate = false — его
	// нет (устройство не обращалось за выпуском).
	Certificate    provisioningport.GetCertificateStatusResponse
	HasCertificate bool
	Failures       []msgbus.FailureCount
}

// Service — поиск устройства по серийному номеру.
type Service struct {
	pool     *pg.Pool
	repo     Repository
	certs    Certificates
	failures Failures
	tenants  Tenants
	clock    clock.Clock
}

// New собирает поиск. certs — nil, если выпуск сертификатов выключен
// (provisioning.addr пуст): сертификата в выдаче нет.
func New(pool *pg.Pool, repo Repository, certs Certificates, failures Failures, tenants Tenants, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, certs: certs, failures: failures, tenants: tenants, clock: clk}
}

// ErrNoSerial — серийный номер не задан.
var ErrNoSerial = errors.New("device: серийный номер для поиска не задан")

// Find ищет устройство по серийному номеру с корпуса. Нет устройства —
// apperr.NotFound. Отказы — по ключам сообщений устройства: у показаний
// конвейера приёма ключ — идентификатор устройства, у событий шины по
// устройству организации — «организация:устройство»
// (msgbus.PartitionKey). Блокировка попыток в прошлом не показывается.
func (s *Service) Find(ctx context.Context, serial string) (Result, error) {
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return Result{}, apperr.InvalidInput(apperr.Violation{Pointer: "/serialNumber", Detail: "серийный номер обязателен", Code: "required"})
	}
	var rec Record
	// И-2 tenant-isolation.md: диагностический поиск устройства по
	// серийному номеру поперёк организаций (devices.find_by_serial).
	err := s.pool.InSystemTx(ctx, pg.RolePlatformAdmin, func(tx pgx.Tx) (err error) {
		rec, err = s.repo.FindBySerial(ctx, tx, serial)
		return err
	})
	if errors.Is(err, domain.ErrDeviceNotFound) {
		return Result{}, apperr.Wrap(apperr.NotFound, err)
	}
	if err != nil {
		return Result{}, fmt.Errorf("device: поиск по серийному номеру: %w", err)
	}
	now := s.clock.Now()
	if !rec.ClaimLockedUntil.After(now) {
		rec.ClaimLockedUntil = time.Time{}
	}
	out := Result{Record: rec}
	d := rec.Device
	if d.TenantID != uuid.Nil {
		t, err := s.tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: d.TenantID})
		switch {
		case err == nil:
			out.TenantName = t.Tenant.Name
		case !apperr.Is(err, apperr.NotFound):
			return Result{}, err
		}
	}
	if s.certs != nil {
		cert, err := s.certs.GetCertificateStatus(ctx, provisioningport.GetCertificateStatusRequest{DeviceID: d.ID})
		switch {
		case err == nil:
			out.Certificate, out.HasCertificate = cert, true
		case !apperr.Is(err, apperr.NotFound):
			return Result{}, err
		}
	}
	keys := [][]byte{[]byte(d.ID.String())}
	if d.TenantID != uuid.Nil {
		keys = append(keys, []byte(msgbus.PartitionKey(d.TenantID, d.ID)))
	}
	if out.Failures, err = s.failures.Recent(ctx, keys, now.Add(-FailureWindow), maxFailureClasses); err != nil {
		return Result{}, err
	}
	return out, nil
}
