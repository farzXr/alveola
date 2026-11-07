package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/app/diagnostics"
	"alveola/internal/device/identity/app/validate"
	"alveola/internal/device/identity/domain"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/pg"
)

// Repository — хранилище устройств (реализация —
// internal/device/identity/adapter/repo.DeviceRepo): разрешение
// устройства, подсчёт привязанных, карточка и перечень.
type Repository interface {
	validate.Repository
	// CountBound — привязанные устройства организации контекста.
	CountBound(ctx context.Context, tx pgx.Tx) (int, error)
	// Get — устройство организации контекста; domain.ErrDeviceNotFound,
	// если его нет.
	Get(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Device, error)
	// List — устройства организации контекста по фильтру.
	List(ctx context.Context, tx pgx.Tx, f ListFilter) ([]domain.Device, error)
	// CountBySite — закреплённые устройства по площадкам (R1.3.5).
	CountBySite(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) (map[uuid.UUID]int32, error)
}

// ListFilter — страница перечня устройств: идентификаторы больше After,
// не больше Limit, фильтр площадок (port.SiteFilter).
type ListFilter struct {
	After             uuid.UUID
	Limit             int
	SiteIDs           []uuid.UUID
	IncludeUnassigned bool
}

// Binder — привязка по коду и отвязка
// (internal/device/identity/app/binding.Manager).
type Binder interface {
	Bind(ctx context.Context, req port.BindDeviceRequest) (domain.Device, error)
	Unbind(ctx context.Context, req port.UnbindDeviceRequest) (domain.Device, domain.ClaimCode, error)
	AssignSite(ctx context.Context, req port.AssignDeviceToSiteRequest) (domain.Device, error)
	DetachSite(ctx context.Context, req port.DetachDeviceFromSiteRequest) (domain.Device, error)
	// ResetClaimCode, ResetAttempts — перевыпуск кода и снятие блокировки
	// попыток организации поддержкой (R1.4.4).
	ResetClaimCode(ctx context.Context, deviceID uuid.UUID) (domain.ClaimCode, error)
	ResetAttempts(ctx context.Context, tenantID uuid.UUID) error
	// ForceRebind — принудительная перепривязка (R1.4.5).
	ForceRebind(ctx context.Context, req port.ForceRebindDeviceRequest) (domain.Device, domain.ClaimCode, error)
}

// Diagnostics — поиск устройства по серийному номеру для консоли
// поддержки (internal/device/identity/app/diagnostics.Service, R1.4.4).
type Diagnostics interface {
	Find(ctx context.Context, serial string) (diagnostics.Result, error)
}

// Option — необязательная зависимость Service.
type Option func(*Service)

// WithDiagnostics — поиск по серийному номеру (FindDeviceBySerial);
// без него — apperr.Internal (служебные подкоманды консоль не обслуживают).
func WithDiagnostics(d Diagnostics) Option { return func(s *Service) { s.diagnostics = d } }

// Service реализует входящий порт port.DeviceRegistry внутри процесса
// (R0–R1; go-module-structure.md, раздел 2.1) и направляет вызов
// прикладному сервису, как компоненты на диаграммах 10f. На R2 тот же
// порт реализует gRPC-клиент.
type Service struct {
	validate *validate.Service
	pool     *pg.Pool
	repo     Repository
	binder   Binder
	// diagnostics — поиск для консоли поддержки (R1.4.4); nil — не собран.
	diagnostics Diagnostics
}

// New собирает сервис модуля. binder — привязка по коду и отвязка; nil —
// не собраны (служебные подкоманды, которым они не нужны: BindDevice и
// UnbindDevice отвечают Internal).
func New(pool *pg.Pool, repo Repository, binder Binder, opts ...Option) *Service {
	s := &Service{validate: validate.New(pool, repo), pool: pool, repo: repo, binder: binder}
	for _, o := range opts {
		o(s)
	}
	return s
}

// errNoSupport — сервис собран без поиска для консоли поддержки или без
// привязки.
var errNoSupport = errors.New("device: операции консоли поддержки не собраны")

// FindDeviceBySerial — port.DeviceRegistry (R1.4.4).
func (s *Service) FindDeviceBySerial(ctx context.Context, req port.FindDeviceBySerialRequest) (port.FindDeviceBySerialResponse, error) {
	if strings.TrimSpace(req.SupportOperator) == "" {
		return port.FindDeviceBySerialResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/support_operator", Detail: "поиск по серийному номеру — только для сотрудника поддержки", Code: "required"})
	}
	if s.diagnostics == nil {
		return port.FindDeviceBySerialResponse{}, apperr.Wrap(apperr.Internal, errNoSupport)
	}
	r, err := s.diagnostics.Find(ctx, req.SerialNumber)
	if err != nil {
		return port.FindDeviceBySerialResponse{}, err
	}
	d := deviceInfo(r.Device)
	d.Room = ""
	out := port.FindDeviceBySerialResponse{Device: d, TenantName: r.TenantName, ClaimLockedUntil: r.ClaimLockedUntil}
	if r.HasCertificate {
		c := r.Certificate
		out.Certificate = &port.CertificateStatus{CertificateSerialHex: c.CertificateSerialHex, State: c.State,
			RevocationReason: c.RevocationReason, IssuedAt: c.IssuedAt, ExpiresAt: c.ExpiresAt, RevokedAt: c.RevokedAt}
	}
	for _, f := range r.Failures {
		out.RecentFailures = append(out.RecentFailures, port.RecentFailure{
			FailureClass: string(f.Class), OccurredAt: f.LastFailed, Count: int32(min(f.Count, math.MaxInt32)), // #nosec G115 -- ограничено выше
		})
	}
	return out, nil
}

// ResetClaimCode — port.DeviceRegistry (R1.4.4): перевыпуск кода
// непривязанного устройства (счёт неудач по устройству обнуляется
// вместе с ним) и, если указана организация обратившегося, снятие
// блокировки её попыток.
func (s *Service) ResetClaimCode(ctx context.Context, req port.ResetClaimCodeRequest) (port.ResetClaimCodeResponse, error) {
	if strings.TrimSpace(req.SupportOperator) == "" {
		return port.ResetClaimCodeResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/support_operator", Detail: "код перевыпускает только сотрудник поддержки", Code: "required"})
	}
	if s.binder == nil {
		return port.ResetClaimCodeResponse{}, apperr.Wrap(apperr.Internal, errNoSupport)
	}
	code, err := s.binder.ResetClaimCode(ctx, req.DeviceID)
	if err != nil {
		return port.ResetClaimCodeResponse{}, err
	}
	if req.TenantID != uuid.Nil {
		if err := s.binder.ResetAttempts(ctx, req.TenantID); err != nil {
			return port.ResetClaimCodeResponse{}, err
		}
	}
	return port.ResetClaimCodeResponse{DeviceID: req.DeviceID, NewClaimCode: code.Display()}, nil
}

// ResolveDevice — port.DeviceRegistry.
func (s *Service) ResolveDevice(ctx context.Context, req port.ResolveDeviceRequest) (port.ResolveDeviceResponse, error) {
	return s.validate.ResolveDevice(ctx, req)
}

// ResolveDevices — port.DeviceRegistry.
func (s *Service) ResolveDevices(ctx context.Context, req port.ResolveDevicesRequest) (port.ResolveDevicesResponse, error) {
	return s.validate.ResolveDevices(ctx, req)
}

// CountDevices — port.DeviceRegistry (FR-11; R0.4.12): привязанные
// устройства в транзакции с контекстом организации — политика RLS
// devices.devices показывает только её строки, и чужая организация даёт
// ноль, а не чужое число.
func (s *Service) CountDevices(ctx context.Context, req port.CountDevicesRequest) (port.CountDevicesResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.CountDevicesResponse{}, errNoTenant
	}
	var (
		n     int
		sites map[uuid.UUID]int32
	)
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		if n, err = s.repo.CountBound(ctx, tx); err != nil {
			return err
		}
		if len(req.SiteIDs) > 0 {
			sites, err = s.repo.CountBySite(ctx, tx, req.SiteIDs)
		}
		return err
	})
	if err != nil {
		return port.CountDevicesResponse{}, fmt.Errorf("device: число устройств: %w", err)
	}
	return port.CountDevicesResponse{BoundCount: int32(min(n, 1<<31-1)), SiteCounts: sites}, nil // #nosec G115 -- ограничено сверху
}

// AssignDeviceToSite — port.DeviceRegistry (FR-54; R1.3.5).
func (s *Service) AssignDeviceToSite(ctx context.Context, req port.AssignDeviceToSiteRequest) (port.AssignDeviceToSiteResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.AssignDeviceToSiteResponse{}, errNoTenant
	}
	if s.binder == nil {
		return port.AssignDeviceToSiteResponse{}, errNoBinder
	}
	d, err := s.binder.AssignSite(ctx, req)
	if err != nil {
		return port.AssignDeviceToSiteResponse{}, err
	}
	return port.AssignDeviceToSiteResponse{Device: deviceInfo(d)}, nil
}

// DetachDeviceFromSite — port.DeviceRegistry (FR-54; R1.3.5).
func (s *Service) DetachDeviceFromSite(ctx context.Context, req port.DetachDeviceFromSiteRequest) (port.DetachDeviceFromSiteResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.DetachDeviceFromSiteResponse{}, errNoTenant
	}
	if s.binder == nil {
		return port.DetachDeviceFromSiteResponse{}, errNoBinder
	}
	d, err := s.binder.DetachSite(ctx, req)
	if err != nil {
		return port.DetachDeviceFromSiteResponse{}, err
	}
	return port.DetachDeviceFromSiteResponse{Device: deviceInfo(d)}, nil
}

var errNoTenant = apperr.InvalidInput(apperr.Violation{
	Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
})

var errNoBinder = errors.New("device: привязка и отвязка не собраны в этом процессе")

// BindDevice — port.DeviceRegistry (FR-14, FR-15; R0.5.2).
func (s *Service) BindDevice(ctx context.Context, req port.BindDeviceRequest) (port.BindDeviceResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.BindDeviceResponse{}, errNoTenant
	}
	if s.binder == nil {
		return port.BindDeviceResponse{}, errNoBinder
	}
	d, err := s.binder.Bind(ctx, req)
	if err != nil {
		return port.BindDeviceResponse{}, err
	}
	return port.BindDeviceResponse{Device: deviceInfo(d)}, nil
}

// UnbindDevice — port.DeviceRegistry (FR-14b; R0.5.4).
func (s *Service) UnbindDevice(ctx context.Context, req port.UnbindDeviceRequest) (port.UnbindDeviceResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.UnbindDeviceResponse{}, errNoTenant
	}
	if s.binder == nil {
		return port.UnbindDeviceResponse{}, errNoBinder
	}
	d, code, err := s.binder.Unbind(ctx, req)
	if err != nil {
		return port.UnbindDeviceResponse{}, err
	}
	return port.UnbindDeviceResponse{Device: deviceInfo(d), NewClaimCode: code.Display()}, nil
}

// GetDevice — port.DeviceRegistry (R0.5.2): карточка в транзакции с
// контекстом организации; чужое и несуществующее — apperr.NotFound.
func (s *Service) GetDevice(ctx context.Context, req port.GetDeviceRequest) (port.GetDeviceResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetDeviceResponse{}, errNoTenant
	}
	var d domain.Device
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		d, err = s.repo.Get(ctx, tx, req.DeviceID)
		return err
	})
	if errors.Is(err, domain.ErrDeviceNotFound) {
		return port.GetDeviceResponse{}, apperr.Wrap(apperr.NotFound, err)
	}
	if err != nil {
		return port.GetDeviceResponse{}, fmt.Errorf("device: карточка устройства: %w", err)
	}
	return port.GetDeviceResponse{Device: deviceInfo(d)}, nil
}

// Пределы страницы (alveola.common.v1.PageRequest).
const (
	defaultPageLimit = 50
	maxPageLimit     = 200
)

// ListDevices — port.DeviceRegistry (R0.5.2). Курсор — непрозрачная
// строка из NextCursor предыдущей страницы (base64url идентификатора
// UUIDv7 последнего устройства); нераспознанный курсор — пустая
// последняя страница, а не ошибка: клиенту курсор непрозрачен.
func (s *Service) ListDevices(ctx context.Context, req port.ListDevicesRequest) (port.ListDevicesResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.ListDevicesResponse{}, errNoTenant
	}
	after, ok := decodeCursor(req.Page.Cursor)
	if !ok {
		return port.ListDevicesResponse{Devices: []port.Device{}}, nil
	}
	limit := int(req.Page.Limit)
	if limit <= 0 {
		limit = defaultPageLimit
	}
	limit = min(limit, maxPageLimit)
	var list []domain.Device
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		// На одну строку больше страницы: так известно, есть ли следующая.
		list, err = s.repo.List(ctx, tx, ListFilter{
			After: after, Limit: limit + 1,
			SiteIDs: req.SiteFilter.SiteIDs, IncludeUnassigned: req.SiteFilter.IncludeUnassigned,
		})
		return err
	})
	if err != nil {
		return port.ListDevicesResponse{}, fmt.Errorf("device: перечень устройств: %w", err)
	}
	out := port.ListDevicesResponse{Devices: make([]port.Device, 0, min(len(list), limit))}
	for i, d := range list {
		if i == limit {
			out.Page.NextCursor = encodeCursor(list[i-1].ID)
			break
		}
		out.Devices = append(out.Devices, deviceInfo(d))
	}
	return out, nil
}

func encodeCursor(id uuid.UUID) string { return base64.RawURLEncoding.EncodeToString(id[:]) }

func decodeCursor(c string) (uuid.UUID, bool) {
	if c == "" {
		return uuid.Nil, true
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil || len(b) != len(uuid.UUID{}) {
		return uuid.Nil, false
	}
	return uuid.UUID(b), true
}

// deviceInfo — устройство в типах порта.
func deviceInfo(d domain.Device) port.Device {
	return port.Device{
		DeviceID:                      d.ID,
		TenantID:                      d.TenantID,
		SerialNumber:                  d.Serial,
		Room:                          d.Room,
		Status:                        d.Status,
		SiteID:                        d.SiteID,
		BindingGeneration:             d.BindingGeneration,
		RequestedTelemetryIntervalSec: d.RequestedTelemetryIntervalSec,
		ReportedTelemetryIntervalSec:  d.ReportedTelemetryIntervalSec,
		ProvisionedAt:                 d.ProvisionedAt,
		BoundAt:                       d.BoundAt,
		UnboundAt:                     d.UnboundAt,
	}
}

// Locator — принадлежность устройств организации для решений о доступе
// (authz.ResourceLocator; platform/authz, R0.2.12): устройство и его
// площадка — по строке devices.devices под общей политикой организации
// субъекта. Чужое и несуществующее — found = false (FR-51).
func (s *Service) Locator() authz.ResourceLocator { return locator{s} }

type locator struct{ s *Service }

func (l locator) Locate(ctx context.Context, tenantID uuid.UUID, r authz.Resource) (authz.Placement, bool, error) {
	id, ok := deviceOf(r)
	if !ok || tenantID == uuid.Nil {
		return authz.Placement{}, false, nil
	}
	var d domain.Device
	err := l.s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) (err error) {
		d, err = l.s.repo.Get(ctx, tx, id)
		return err
	})
	if errors.Is(err, domain.ErrDeviceNotFound) {
		return authz.Placement{}, false, nil
	}
	if err != nil {
		return authz.Placement{}, false, err
	}
	return authz.Placement{SiteID: d.SiteID}, true, nil
}

// deviceOf — идентификатор устройства ресурса; ресурс другого типа и
// неразбираемый идентификатор — устройства нет (FR-51).
func deviceOf(r authz.Resource) (uuid.UUID, bool) {
	if r.Type != authz.ResourceDevice {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(r.ID)
	return id, err == nil
}

// Проверка на этапе компиляции.
var _ port.DeviceRegistry = (*Service)(nil)

// ForceRebindDevice — port.DeviceRegistry (R1.4.5).
func (s *Service) ForceRebindDevice(ctx context.Context, req port.ForceRebindDeviceRequest) (port.ForceRebindDeviceResponse, error) {
	if strings.TrimSpace(req.SupportOperator) == "" {
		return port.ForceRebindDeviceResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/support_operator", Detail: "перепривязывает только сотрудник поддержки", Code: "required"})
	}
	if s.binder == nil {
		return port.ForceRebindDeviceResponse{}, apperr.Wrap(apperr.Internal, errNoSupport)
	}
	d, code, err := s.binder.ForceRebind(ctx, req)
	if err != nil {
		return port.ForceRebindDeviceResponse{}, err
	}
	return port.ForceRebindDeviceResponse{Device: deviceInfo(d), NewClaimCode: code.Display()}, nil
}

// PurgeTenantData — port.DeviceRegistry (FR-47, R1.5.3): привязанные
// устройства организации отвязываются по одному тем же путём, что
// отвязка администратором (функция devices.unbind, И-2; отношения движка
// и событие UNBOUND с отзывом сертификата — в той же транзакции). Страницы
// читаются с начала, пока устройства есть: отвязанное из перечня
// выпадает. Устройство, отвязанное параллельно, — не ошибка.
func (s *Service) PurgeTenantData(ctx context.Context, req port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.PurgeTenantDataResponse{}, errNoTenant
	}
	if s.binder == nil {
		return port.PurgeTenantDataResponse{}, errNoBinder
	}
	var out port.PurgeTenantDataResponse
	seen := map[uuid.UUID]bool{}
	for {
		var page []domain.Device
		err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
			page, err = s.repo.List(ctx, tx, ListFilter{Limit: maxPageLimit})
			return err
		})
		if err != nil {
			return out, fmt.Errorf("device: устройства организации: %w", err)
		}
		if len(page) == 0 {
			return out, nil
		}
		for _, d := range page {
			if seen[d.ID] {
				// Устройство осталось в организации после отвязки — повтор
				// пройдёт тот же путь: прервать, задание повторит шаг.
				return out, fmt.Errorf("device: устройство %s не отвязано", d.ID)
			}
			seen[d.ID] = true
			_, _, err := s.binder.Unbind(ctx, port.UnbindDeviceRequest{TenantID: req.TenantID, DeviceID: d.ID})
			if err != nil && !apperr.Is(err, apperr.NotFound) {
				return out, fmt.Errorf("device: отвязка устройства %s: %w", d.ID, err)
			}
			if err == nil {
				out.UnboundDevices++
			}
		}
	}
}
