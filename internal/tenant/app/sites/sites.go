// Package sites — площадки организации (BR-28; FR-53, FR-59; US-206;
// alveola.tenant.v1.TenantService: CreateSite, RenameSite, ListSites,
// GetSite, DeleteSite; R1.3.5): создание с пределом площадок тарифа,
// переименование с версией (If-Match), удаление с проверкой ссылок и
// источник принадлежности площадок для решений о доступе
// (authz.ResourceLocator).
//
// Площадки живут в схеме tenants, устройства — в devices, правила — в
// rules: внешнего ключа между ними нет (06-data-contracts.md, раздел
// 4.1.1), и целостность обеспечивается поведением — проверкой при записи
// ссылки (GetSite вызывает Device Identity) и запретом удаления площадки
// со ссылками (DeleteSite опрашивает Device Identity и Monitoring &
// Rules).
package sites

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	deviceport "alveola/internal/device/identity/port"
	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// Repository — площадки (исходящий порт; реализация —
// internal/tenant/adapter/repo.SiteRepo).
type Repository interface {
	Insert(ctx context.Context, tx pgx.Tx, s domain.Site) error
	Get(ctx context.Context, tx pgx.Tx, id uuid.UUID, forUpdate bool) (domain.Site, error)
	Update(ctx context.Context, tx pgx.Tx, s domain.Site) error
	List(ctx context.Context, tx pgx.Tx, after Cursor, limit int32, ids []uuid.UUID) ([]domain.Site, error)
	Archive(ctx context.Context, tx pgx.Tx, id uuid.UUID, at time.Time) error
	Restore(ctx context.Context, tx pgx.Tx, id uuid.UUID) error
	Delete(ctx context.Context, tx pgx.Tx, id uuid.UUID) error
}

// Quota — предел площадок тарифа (quota.Service.CheckSite, R0.4.11):
// проверка в транзакции создания под консультативной блокировкой.
type Quota interface {
	CheckSite(ctx context.Context, tx pgx.Tx) (domain.Usage, error)
}

// Relations — отношения площадки в движке авторизации (relation.Writer над
// tenants.outbox).
type Relations interface {
	AddSite(ctx context.Context, tx pgx.Tx, tenantID, siteID uuid.UUID) error
	RemoveSite(ctx context.Context, tx pgx.Tx, tenantID, siteID uuid.UUID) error
}

// SiteRoles — роли на удаляемой площадке (siteroles.Service, R1.3.6):
// строки, отношения по ключу каждой роли и события — в транзакции
// удаления.
type SiteRoles interface {
	RemoveSite(ctx context.Context, tx pgx.Tx, tenantID, siteID uuid.UUID) error
}

// Devices — устройства площадки: порт Device Identity (перечень — ссылки,
// блокирующие удаление, FR-59; синхронный опрос).
type Devices interface {
	ListDevices(ctx context.Context, req deviceport.ListDevicesRequest) (deviceport.ListDevicesResponse, error)
}

// DeviceCounter — число закреплённых устройств по площадкам
// (Site.device_count): проекция device.binding.changed в схеме tenants
// (deviceusage.Projection, R2.5.5), без вызова Device Identity.
type DeviceCounter interface {
	CountDevices(ctx context.Context, req deviceport.CountDevicesRequest) (deviceport.CountDevicesResponse, error)
}

// Rules — правила площадки: порт Monitoring & Rules (ссылки, блокирующие
// удаление, FR-59).
type Rules interface {
	ListRules(ctx context.Context, req monitoringport.ListRulesRequest) (monitoringport.ListRulesResponse, error)
}

// Deps — зависимости сервиса.
type Deps struct {
	Pool      *pg.Pool
	Repo      Repository
	Quota     Quota
	Relations Relations
	// SiteRoles — роли на площадках (R1.3.6); nil — ролей нет.
	SiteRoles SiteRoles
	// Devices, Rules — nil: процесс без них (служебные подкоманды) —
	// удаление недоступно.
	Devices Devices
	Rules   Rules
	// Counts — nil: число устройств площадок 0 (служебные подкоманды).
	Counts DeviceCounter
	Clock  clock.Clock
}

// Service — площадки.
type Service struct {
	pool      *pg.Pool
	repo      Repository
	quota     Quota
	relations Relations
	siteRoles SiteRoles
	devices   Devices
	rules     Rules
	counts    DeviceCounter
	clock     clock.Clock
}

// New возвращает сервис.
func New(d Deps) *Service {
	return &Service{pool: d.Pool, repo: d.Repo, quota: d.Quota, relations: d.Relations, siteRoles: d.SiteRoles, devices: d.Devices,
		rules: d.Rules, counts: d.Counts, clock: d.Clock}
}

// Пояснения отказов для клиента (apperr.Explained).
const (
	nameTakenDetail = "Площадка с таким именем уже есть в организации."
	notEmptyDetail  = "На площадку ссылаются устройства или правила: открепите их, затем удалите площадку."
)

// CreateSite — port.Tenant.
func (s *Service) CreateSite(ctx context.Context, req port.CreateSiteRequest) (port.CreateSiteResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.CreateSiteResponse{}, errNoTenant
	}
	id, err := uuid.NewV7()
	if err != nil {
		return port.CreateSiteResponse{}, fmt.Errorf("tenant: идентификатор площадки: %w", err)
	}
	site, err := domain.NewSite(id, req.TenantID, req.Name, req.Description, s.clock.Now())
	if err != nil {
		return port.CreateSiteResponse{}, invalid(err)
	}
	err = s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		if _, err := s.quota.CheckSite(ctx, tx); err != nil {
			return err
		}
		if err := s.repo.Insert(ctx, tx, site); err != nil {
			return err
		}
		return s.relations.AddSite(ctx, tx, req.TenantID, site.ID)
	})
	if err != nil {
		return port.CreateSiteResponse{}, siteError(err, "создание площадки")
	}
	return port.CreateSiteResponse{Site: info(site, 0)}, nil
}

// RenameSite — port.Tenant. Версия сверяется под блокировкой строки:
// параллельное изменение, прошедшее между чтением и записью, иначе
// затёрлось бы молча.
func (s *Service) RenameSite(ctx context.Context, req port.RenameSiteRequest) (port.RenameSiteResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.RenameSiteResponse{}, errNoTenant
	}
	var site domain.Site
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		if site, err = s.repo.Get(ctx, tx, req.SiteID, true); err != nil {
			return err
		}
		if req.IfMatch != site.ETag() {
			return errVersion
		}
		if err := site.Rename(req.Name, req.Description); err != nil {
			return invalid(err)
		}
		return s.repo.Update(ctx, tx, site)
	})
	if err != nil {
		return port.RenameSiteResponse{}, siteError(err, "изменение площадки")
	}
	counts, err := s.count(ctx, req.TenantID, []uuid.UUID{site.ID})
	if err != nil {
		return port.RenameSiteResponse{}, err
	}
	return port.RenameSiteResponse{Site: info(site, counts[site.ID])}, nil
}

// errVersion — If-Match не совпал с версией площадки.
var errVersion = errors.New("tenant: площадка изменена другим запросом")

// GetSite — port.Tenant.
func (s *Service) GetSite(ctx context.Context, req port.GetSiteRequest) (port.GetSiteResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetSiteResponse{}, errNoTenant
	}
	var site domain.Site
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		site, err = s.repo.Get(ctx, tx, req.SiteID, false)
		return err
	})
	if err != nil {
		return port.GetSiteResponse{}, siteError(err, "чтение площадки")
	}
	counts, err := s.count(ctx, req.TenantID, []uuid.UUID{site.ID})
	if err != nil {
		return port.GetSiteResponse{}, err
	}
	return port.GetSiteResponse{Site: info(site, counts[site.ID])}, nil
}

// Пределы страницы перечня (контракт: limit 1…200).
const (
	defaultPageLimit int32 = 50
	maxPageLimit     int32 = 200
)

// Cursor — ключ страницы перечня: имя и идентификатор последней площадки
// предыдущей страницы (порядок — по имени). Нулевое — начало.
type Cursor struct {
	Name   string    `json:"n"`
	SiteID uuid.UUID `json:"i"`
}

// ListSites — port.Tenant: действующие площадки по имени.
// Нераспознанный курсор — пустая последняя страница (как у участников).
func (s *Service) ListSites(ctx context.Context, req port.ListSitesRequest) (port.ListSitesResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.ListSitesResponse{}, errNoTenant
	}
	after, ok := decodeCursor(req.Page.Cursor)
	if !ok {
		return port.ListSitesResponse{Sites: []port.SiteInfo{}}, nil
	}
	limit := req.Page.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	limit = min(limit, maxPageLimit)
	var list []domain.Site
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		list, err = s.repo.List(ctx, tx, after, limit+1, req.SiteIDs)
		return err
	})
	if err != nil {
		return port.ListSitesResponse{}, fmt.Errorf("tenant: перечень площадок: %w", err)
	}
	out := port.ListSitesResponse{Sites: make([]port.SiteInfo, 0, min(len(list), int(limit)))}
	if len(list) > int(limit) {
		last := list[limit-1]
		out.Page.NextCursor = encodeCursor(Cursor{Name: last.Name, SiteID: last.ID})
		list = list[:limit]
	}
	ids := make([]uuid.UUID, 0, len(list))
	for _, site := range list {
		ids = append(ids, site.ID)
	}
	counts, err := s.count(ctx, req.TenantID, ids)
	if err != nil {
		return port.ListSitesResponse{}, err
	}
	for _, site := range list {
		out.Sites = append(out.Sites, info(site, counts[site.ID]))
	}
	return out, nil
}

// maxReferences — сколько удерживающих ресурсов каждого вида перечисляет
// отказ удаления: перечень нужен, чтобы знать, что открепить, и сотни
// строк в ответе этому не помогают.
const maxReferences = 100

var errNoRefs = errors.New("tenant: удаление площадки: порты устройств и правил не подключены")

// DeleteSite — port.Tenant (FR-59; 06-data-contracts.md, раздел 4.1.1, п.
// 2). Порядок существен: сначала архивация (GetSite отвечает «не
// найдена», и новые ссылки не появляются), затем опрос модулей — опрос до
// архивации давал бы гонку «проверил и изменил». Ссылки есть — архивация
// снимается, и отказ перечисляет их; нет — строка удаляется вместе со
// всеми отношениями площадки в движке.
func (s *Service) DeleteSite(ctx context.Context, req port.DeleteSiteRequest) (port.DeleteSiteResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.DeleteSiteResponse{}, errNoTenant
	}
	if s.devices == nil || s.rules == nil {
		return port.DeleteSiteResponse{}, errNoRefs
	}
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		if _, err := s.repo.Get(ctx, tx, req.SiteID, true); err != nil {
			return err
		}
		return s.repo.Archive(ctx, tx, req.SiteID, s.clock.Now())
	})
	if err != nil {
		return port.DeleteSiteResponse{}, siteError(err, "удаление площадки")
	}
	refs, refErr := s.references(ctx, req.TenantID, req.SiteID)
	if refErr != nil || len(refs) > 0 {
		// Архивация снимается и при отказе опроса: удаление не выполнено,
		// площадка должна остаться действующей.
		if err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
			return s.repo.Restore(ctx, tx, req.SiteID)
		}); err != nil {
			return port.DeleteSiteResponse{}, errors.Join(refErr, fmt.Errorf("tenant: снятие архивации площадки: %w", err))
		}
		if refErr != nil {
			return port.DeleteSiteResponse{}, refErr
		}
		return port.DeleteSiteResponse{}, apperr.Blocked(refs, domain.ErrSiteNotEmpty, notEmptyDetail)
	}
	err = s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		// Роли на площадке — первыми и по ключу каждой роли (R1.3.6): общее
		// удаление site:S#* ниже идёт ключом организации площадки, и
		// ожидающая публикации выдача роли (другой ключ) прошла бы после
		// него.
		if s.siteRoles != nil {
			if err := s.siteRoles.RemoveSite(ctx, tx, req.TenantID, req.SiteID); err != nil {
				return err
			}
		}
		if err := s.repo.Delete(ctx, tx, req.SiteID); err != nil {
			return err
		}
		return s.relations.RemoveSite(ctx, tx, req.TenantID, req.SiteID)
	})
	if err != nil {
		return port.DeleteSiteResponse{}, fmt.Errorf("tenant: удаление площадки: %w", err)
	}
	return port.DeleteSiteResponse{Deleted: true}, nil
}

// references — устройства, закреплённые за площадкой, и правила площадки.
func (s *Service) references(ctx context.Context, tenantID, siteID uuid.UUID) ([]apperr.Reference, error) {
	devices, err := s.devices.ListDevices(ctx, deviceport.ListDevicesRequest{
		TenantID: tenantID, SiteFilter: deviceport.SiteFilter{SiteIDs: []uuid.UUID{siteID}},
		Page: deviceport.PageRequest{Limit: maxReferences},
	})
	if err != nil {
		return nil, fmt.Errorf("tenant: устройства площадки: %w", err)
	}
	rules, err := s.rules.ListRules(ctx, monitoringport.ListRulesRequest{
		TenantID: tenantID, SiteIDs: []uuid.UUID{siteID}, Page: monitoringport.PageRequest{Limit: maxReferences},
	})
	if err != nil {
		return nil, fmt.Errorf("tenant: правила площадки: %w", err)
	}
	var refs []apperr.Reference
	for _, d := range devices.Devices {
		refs = append(refs, apperr.Reference{Type: "device", ID: d.DeviceID.String()})
	}
	for _, r := range rules.Rules {
		if r.SiteID == siteID {
			refs = append(refs, apperr.Reference{Type: "rule", ID: r.RuleID.String()})
		}
	}
	return refs, nil
}

// count — закреплённые устройства по площадкам ids (проекция устройств).
func (s *Service) count(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]int32, error) {
	out := map[uuid.UUID]int32{}
	if s.counts == nil || len(ids) == 0 {
		return out, nil
	}
	resp, err := s.counts.CountDevices(ctx, deviceport.CountDevicesRequest{TenantID: tenantID, SiteIDs: ids})
	if err != nil {
		return nil, fmt.Errorf("tenant: устройства площадок: %w", err)
	}
	for id, n := range resp.SiteCounts {
		out[id] = n
	}
	return out, nil
}

// Locate — authz.ResourceLocator для площадок: принадлежит ли площадка
// организации tenantID (действующая; архивированная — нет).
func (s *Service) Locate(ctx context.Context, tenantID uuid.UUID, r authz.Resource) (authz.Placement, bool, error) {
	if r.Type != authz.ResourceSite {
		return authz.Placement{}, false, nil
	}
	id, parseErr := uuid.Parse(r.ID)
	if parseErr != nil {
		// Неразбираемый идентификатор — площадки нет (FR-51), а не отказ
		// источника.
		return authz.Placement{}, false, nil //nolint:nilerr // отсутствие ресурса, не ошибка
	}
	var found bool
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := s.repo.Get(ctx, tx, id, false)
		if errors.Is(err, domain.ErrSiteNotFound) {
			return nil
		}
		found = err == nil
		return err
	})
	if err != nil {
		return authz.Placement{}, false, fmt.Errorf("tenant: принадлежность площадки: %w", err)
	}
	return authz.Placement{SiteID: id}, found, nil
}

// Проверка на этапе компиляции.
var _ authz.ResourceLocator = (*Service)(nil)

func info(s domain.Site, devices int32) port.SiteInfo {
	return port.SiteInfo{
		SiteID: s.ID, TenantID: s.TenantID, Name: s.Name, Description: s.Description,
		DeviceCount: devices, CreatedAt: s.CreatedAt, ETag: s.ETag(),
	}
}

var errNoTenant = apperr.InvalidInput(apperr.Violation{
	Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
})

// invalid — нарушение проверки полей с указателем поля контракта.
func invalid(err error) error {
	var v apperr.Violation
	switch {
	case errors.Is(err, domain.ErrInvalidSiteName):
		v = apperr.Violation{Pointer: "/name", Detail: "имя площадки — от 1 до 100 символов", Code: "out-of-range"}
	case errors.Is(err, domain.ErrInvalidSiteDescription):
		v = apperr.Violation{Pointer: "/description", Detail: "описание — до 500 символов", Code: "too-long"}
	default:
		return err
	}
	return &apperr.Error{Kind: apperr.Invalid, Err: err, Violations: []apperr.Violation{v}}
}

// siteError — вид ошибки на границе модуля.
func siteError(err error, op string) error {
	switch {
	case apperr.KindOf(err) != apperr.Internal:
		return err // уже с видом: предел тарифа, нарушение полей
	case errors.Is(err, domain.ErrSiteNotFound):
		return apperr.Wrap(apperr.NotFound, err)
	case errors.Is(err, domain.ErrSiteNameTaken):
		return apperr.Explained(apperr.Conflict, err, nameTakenDetail)
	case errors.Is(err, errVersion):
		return apperr.Wrap(apperr.PreconditionFailed, err)
	default:
		return fmt.Errorf("tenant: %s: %w", op, err)
	}
}

// encodeCursor и decodeCursor — курсор перечня: base64url от JSON
// Cursor. Пустой — начало перечня.
func encodeCursor(c Cursor) string {
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (Cursor, bool) {
	if s == "" {
		return Cursor{}, true
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Cursor{}, false
	}
	var c Cursor
	if err := json.Unmarshal(b, &c); err != nil || c.SiteID == uuid.Nil {
		return Cursor{}, false
	}
	return c, true
}
