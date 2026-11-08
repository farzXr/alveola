// Package binding — привязка устройства к организации по серийному
// номеру и коду привязки (C4 L4 10f/08-binding-manager.puml, Binding
// Manager; 10f/06-claim-code-verifier.puml; FR-14, FR-15; US-302).
//
// Порядок привязки (10f/08, bindFlow): попытка учитывается ограничителем
// попыток ДО проверки кода и отдельно от привязки (шаг 0, R0.5.3;
// app/claim), затем — одна транзакция под ролью alveola_binder с
// контекстом организации (И-1, tenant-isolation.md):
//
//  1. консультативная блокировка предела устройств организации;
//  2. непривязанное устройство по серийному номеру и имитовставка его
//     кода — строки блокируются до конца транзакции;
//  3. сверка имитовставки введённого кода за постоянное время; любой
//     отказ — одна ошибка ErrClaimRejected;
//  4. предел устройств тарифа (FR-15);
//  5. организация, копия её статуса, срок хранения по тарифу, номер
//     привязки + 1; код погашается (одноразовость, FR-14b);
//  6. роль возвращается к рабочей (pg.LeaveSystemRole), и событие
//     device.binding.changed (BOUND) и отношение
//     device:D#organization@organization:T движка авторизации (R1.3.2)
//     записываются в devices.outbox общей политикой — в той же транзакции.
package binding

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	adminport "alveola/internal/admin/port"
	"alveola/internal/device/identity/app/claim"
	"alveola/internal/device/identity/app/devicequota"
	"alveola/internal/device/identity/domain"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	tenantport "alveola/internal/tenant/port"
)

// FailureFloor — нижняя граница длительности отказа привязки. Работа
// всех отказов одинакова (один запрос по уникальному индексу и одна
// имитовставка), а граница поглощает остаточную разницу — например,
// чтение строки найденного устройства против пустой выборки — и шум
// планировщика: время ответа не отличает неверный код от несуществующего
// устройства (US-302; C4 L4 10a/13-error-mapper.puml, TimingEqualizer).
// Значение — верхняя оценка неуспешной попытки под нагрузкой (запрос
// PostgreSQL с блокировкой строки, обращение к Redis с R0.5.3); заодно
// оно замедляет перебор.
const FailureFloor = 250 * time.Millisecond

// MAC — имитовставка кода привязки (platform/crypto.MAC).
type MAC interface {
	Sum(msg []byte) []byte
	// Equal сравнивает за время, не зависящее от содержимого.
	Equal(a, b []byte) bool
}

// Repository — устройства и коды привязки (исходящий порт; реализация —
// internal/device/identity/adapter/repo.DeviceRepo). Методы до Get
// выполняются под ролью alveola_binder, Get — под рабочей.
type Repository interface {
	// FindClaim — непривязанное устройство с серийным номером serial и
	// имитовставка его кода; строки блокируются до конца транзакции. Нет
	// такого устройства (не существует, привязано, заблокировано) —
	// domain.ErrDeviceNotFound.
	FindClaim(ctx context.Context, tx pgx.Tx, serial string) (domain.Claim, error)
	// CountBound — привязанные устройства организации контекста.
	CountBound(ctx context.Context, tx pgx.Tx) (int, error)
	// Bind записывает привязку и возвращает новый номер привязки.
	Bind(ctx context.Context, tx pgx.Tx, b domain.Binding) (int64, error)
	// ConsumeClaim гасит код привязки устройства и сбрасывает счётчик
	// неуспешных попыток.
	ConsumeClaim(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) error
	// Get — устройство организации контекста; domain.ErrDeviceNotFound,
	// если его нет.
	Get(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Device, error)
	// Unbind отвязывает устройство организации tenantID функцией
	// devices.unbind (роль alveola_platform_admin, И-2) с новым кодом и
	// возвращает строку ДО отвязки; domain.ErrDeviceNotFound — устройства
	// нет, оно не привязано или чужое.
	Unbind(ctx context.Context, tx pgx.Tx, deviceID, tenantID uuid.UUID, codeMAC []byte, at time.Time) (domain.Device, error)
	// Block — блокировка скомпрометированного устройства функцией
	// devices.block (R1.6.2): строка ДО блокировки; устройства нет, оно не
	// привязано или привязано к другой организации — domain.ErrDeviceNotFound.
	Block(ctx context.Context, tx pgx.Tx, deviceID, tenantID uuid.UUID, at time.Time) (domain.Device, error)
	// Rebind — принудительная перепривязка функцией devices.rebind (роль
	// alveola_platform_admin, И-2) и новый код; возвращает строку ДО
	// перепривязки; domain.ErrDeviceNotFound — устройства нет, оно не
	// привязано или привязано не к ожидаемой организации (R1.4.5).
	Rebind(ctx context.Context, tx pgx.Tx, r Rebinding) (domain.Device, error)
	// ReissueClaim — новый код непривязанного устройства, счёт попыток
	// сброшен (роль alveola_binder); domain.ErrDeviceNotFound — устройства
	// нет либо оно привязано.
	ReissueClaim(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, codeMAC []byte, at time.Time) error
	// SetSite — площадка привязанного устройства организации контекста
	// (uuid.Nil — открепить) под рабочей ролью; возвращает устройство ДО
	// изменения; domain.ErrDeviceNotFound — нет или не привязано (R1.3.5).
	SetSite(ctx context.Context, tx pgx.Tx, deviceID, siteID uuid.UUID) (domain.Device, error)
}

// AttemptLimiter — ограничение неуспешных попыток привязки
// (internal/device/identity/app/claim.Limiter, FR-14a).
type AttemptLimiter interface {
	// Reserve учитывает попытку до проверки кода; Allowed = false —
	// попытки заблокированы.
	Reserve(ctx context.Context, a claim.Attempt) (claim.Decision, error)
	// Verified — код попытки верен: счёт неудач обнуляется.
	Verified(ctx context.Context, a claim.Attempt, deviceID uuid.UUID)
	// ResetTenant — снятие блокировки попыток организации поддержкой
	// (R1.4.4).
	ResetTenant(ctx context.Context, tenantID uuid.UUID) error
}

// Relations — отношения движка авторизации (relation.Writer над
// devices.outbox, R1.3.2): организация устройства и его площадка
// (authorization-model.md, раздел 4).
type Relations interface {
	BindDevice(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID) error
	UnbindDevice(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID) error
	SetDeviceSite(ctx context.Context, tx pgx.Tx, tenantID, deviceID, siteID uuid.UUID) error
	DetachDeviceSite(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID) error
}

// Manager — привязка устройств.
type Manager struct {
	pool      *pg.Pool
	repo      Repository
	tenants   Tenants
	events    msgbus.Publisher
	relations Relations
	mac       MAC
	limiter   AttemptLimiter
	clock     clock.Clock
	floor     time.Duration
	wait      func(ctx context.Context, d time.Duration)
	random    io.Reader
}

// Option — необязательный параметр Manager.
type Option func(*Manager)

// WithFailureFloor задаёт нижнюю границу длительности отказа и функцию
// ожидания (тесты подставляют свою, чтобы не ждать и проверить, что
// ожидание было).
func WithFailureFloor(floor time.Duration, wait func(ctx context.Context, d time.Duration)) Option {
	return func(m *Manager) { m.floor, m.wait = floor, wait }
}

// Tenants — используемая часть порта модуля tenant: статус организации,
// пределы тарифа, площадка (в сервисе devices — клиент gRPC, R2.5.5).
type Tenants interface {
	GetTenant(ctx context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error)
	GetPlanLimits(ctx context.Context, req tenantport.GetPlanLimitsRequest) (tenantport.GetPlanLimitsResponse, error)
	GetSite(ctx context.Context, req tenantport.GetSiteRequest) (tenantport.GetSiteResponse, error)
}

// New собирает привязку. tenants — порт модуля tenant: статус
// организации и пределы её тарифа; events — публикатор исходящей таблицы
// devices.outbox; relations — запись отношений в ту же таблицу (R1.3.2);
// mac — имитовставка с ключом crypto.hmac_key; limiter — ограничение
// неуспешных попыток (R0.5.3).
func New(pool *pg.Pool, repo Repository, tenants Tenants, events msgbus.Publisher, relations Relations,
	mac MAC, limiter AttemptLimiter, clk clock.Clock, opts ...Option) *Manager {
	m := &Manager{pool: pool, repo: repo, tenants: tenants, events: events, relations: relations, mac: mac,
		limiter: limiter, clock: clk, floor: FailureFloor, wait: sleep, random: rand.Reader}
	for _, o := range opts {
		o(m)
	}
	return m
}

// sleep ждёт d или отмены ctx.
func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// dummyMAC — имитовставка, с которой сверяется код, когда устройства нет
// или его код погашен: сравнение выполняется всегда, и путь «устройства
// нет» не короче пути «код неверен».
var dummyMAC = make([]byte, 32)

// Bind привязывает устройство (port.DeviceRegistry.BindDevice).
func (m *Manager) Bind(ctx context.Context, req port.BindDeviceRequest) (domain.Device, error) {
	start := m.clock.Now()
	serial := strings.TrimSpace(req.SerialNumber)
	if serial == "" {
		return domain.Device{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/serialNumber", Detail: "серийный номер обязателен", Code: "required",
		})
	}
	code, err := domain.ParseClaimCode(req.ClaimCode)
	if err != nil {
		// Формат кода публичен (10 символов base32): отказ по формату не
		// говорит ничего об устройстве и попыткой подбора не считается.
		return domain.Device{}, &apperr.Error{Kind: apperr.Invalid, Err: err, Violations: []apperr.Violation{{
			Pointer: "/claimCode", Detail: "код привязки — 10 символов с корпуса устройства", Code: "invalid-format",
		}}}
	}
	room, err := domain.NormalizeRoom(req.Room)
	if err != nil {
		return domain.Device{}, &apperr.Error{Kind: apperr.Invalid, Err: err, Violations: []apperr.Violation{{
			Pointer: "/room", Detail: "подпись помещения — до 100 символов", Code: "too-long",
		}}}
	}
	if req.SiteID != uuid.Nil {
		// Площадка для закрепления сразу при привязке (FR-54) проверяется
		// до попытки: её отсутствие — ошибка ввода, а не неудачная попытка
		// подбора кода.
		if err := m.checkSite(ctx, req.TenantID, req.SiteID); err != nil {
			return domain.Device{}, err
		}
	}
	tenant, err := m.tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: req.TenantID})
	if err != nil {
		return domain.Device{}, err
	}
	status := domain.TenantStatus(tenant.Tenant.Status)
	if !status.AcceptsDevices() {
		return domain.Device{}, apperr.Explained(apperr.Conflict, domain.ErrTenantNotOperational, refusal(status))
	}
	limits, err := m.tenants.GetPlanLimits(ctx, tenantport.GetPlanLimitsRequest{TenantID: req.TenantID})
	if err != nil {
		return domain.Device{}, err
	}

	// Попытка учитывается ДО проверки кода и фиксируется отдельно от
	// транзакции привязки (10f/07): откат неудачной привязки счёт не
	// откатывает. Заблокированная попытка отвечает так же, как неверный
	// код, — тем же 404 и через то же время (uniformResponseRule).
	attempt := claim.Attempt{Serial: serial, TenantID: req.TenantID, UserID: req.RequestedBy, Addr: req.ClientAddress}
	decision, err := m.limiter.Reserve(ctx, attempt)
	if err != nil {
		return domain.Device{}, err
	}
	if !decision.Allowed {
		m.equalize(ctx, start)
		return domain.Device{}, apperr.Wrap(apperr.NotFound, domain.ErrClaimRejected)
	}

	var (
		d        domain.Device
		verified uuid.UUID
	)
	// И-1 tenant-isolation.md: привязка непривязанного устройства к
	// организации контекста — под общей политикой строка не видна.
	err = m.pool.InSystemTenantTx(ctx, pg.RoleBinder, req.TenantID, func(tx pgx.Tx) error {
		c, err := m.verify(ctx, tx, serial, code)
		if err != nil {
			return err
		}
		verified = c.DeviceID
		used, err := devicequota.Check(ctx, tx, m.repo, req.TenantID, limits.DeviceLimit)
		if err != nil {
			return err
		}
		b, err := domain.NewBinding(c.DeviceID, req.TenantID, status, limits.HistoryRetentionDays, room, m.clock.Now())
		if err != nil {
			return err
		}
		generation, err := m.repo.Bind(ctx, tx, b)
		if err != nil {
			return err
		}
		if err := m.repo.ConsumeClaim(ctx, tx, b.DeviceID); err != nil {
			return err
		}
		// Служебная часть выполнена: площадка, событие и чтение карточки —
		// общей политикой рабочей роли с контекстом организации (роли
		// alveola_binder колонка site_id не выдана, И-1).
		if err := pg.LeaveSystemRole(ctx, tx); err != nil {
			return err
		}
		if req.SiteID != uuid.Nil {
			if _, err := m.repo.SetSite(ctx, tx, b.DeviceID, req.SiteID); err != nil {
				return err
			}
		}
		if d, err = m.repo.Get(ctx, tx, b.DeviceID); err != nil {
			return err
		}
		if err := m.relations.BindDevice(ctx, tx, b.TenantID, b.DeviceID); err != nil {
			return err
		}
		ev := port.DeviceBindingChanged{
			DeviceID:          b.DeviceID,
			ChangeKind:        port.BindingBound,
			CurrentTenantID:   &b.TenantID,
			BindingGeneration: generation,
			ChangedAt:         msgbus.At(b.BoundAt),
		}
		if req.SiteID != uuid.Nil {
			if err := m.relations.SetDeviceSite(ctx, tx, b.TenantID, b.DeviceID, req.SiteID); err != nil {
				return err
			}
			ev.CurrentSiteID = &req.SiteID
		}
		if err := publish(ctx, tx, m.events, ev, b.TenantID, b.BoundAt); err != nil {
			return err
		}
		// Журнал действий организации (FR-35a, R2.7.1).
		if err := adminport.PublishActivity(ctx, tx, m.events, adminport.UserActivity(b.TenantID, req.RequestedBy,
			adminport.ActivityDeviceBound, adminport.TargetDevice, b.DeviceID.String(), req.SiteID, b.BoundAt)); err != nil {
			return err
		}
		return publishThreshold(ctx, tx, m.events, b.TenantID, used, limits.DeviceLimit, b.BoundAt)
	})
	if verified != uuid.Nil {
		// Код верен — и при успехе, и при отказе по пределу тарифа: счёт
		// неудач обнуляется («не более 5 подряд», FR-14a).
		m.limiter.Verified(ctx, attempt, verified)
	}
	switch {
	case errors.Is(err, domain.ErrClaimRejected):
		m.equalize(ctx, start)
		return domain.Device{}, apperr.Wrap(apperr.NotFound, err)
	case apperr.Is(err, apperr.QuotaExceeded):
		return domain.Device{}, err
	case errors.Is(err, domain.ErrTenantNotOperational):
		return domain.Device{}, apperr.Explained(apperr.Conflict, err, refusal(status))
	case err != nil:
		return domain.Device{}, fmt.Errorf("device: привязка устройства: %w", err)
	}
	return d, nil
}

// checkSite — площадка siteID действующая и принадлежит организации
// tenantID: вызов Tenant Management (GetSite) — замена внешнему ключу
// между схемами (06-data-contracts.md, раздел 4.1.1, п. 1). Её нет, она
// чужая или удаляется — apperr.Invalid с полем /siteId: это ошибка
// значения в теле запроса, а не отсутствие ресурса пути.
func (m *Manager) checkSite(ctx context.Context, tenantID, siteID uuid.UUID) error {
	_, err := m.tenants.GetSite(ctx, tenantport.GetSiteRequest{TenantID: tenantID, SiteID: siteID})
	if apperr.Is(err, apperr.NotFound) {
		return &apperr.Error{Kind: apperr.Invalid, Err: err, Violations: []apperr.Violation{{
			Pointer: "/siteId", Detail: "площадка не найдена", Code: "not-found",
		}}}
	}
	return err
}

// AssignSite закрепляет устройство за площадкой
// (port.DeviceRegistry.AssignDeviceToSite; FR-54; R1.3.5) — одна
// транзакция с контекстом организации: площадка устройства (не более
// одной — прежняя заменяется), отношение device:D#site вместо прежнего
// одной записью outbox (устройство не бывает на двух площадках, BR-28) и
// device.binding.changed — SITE_ASSIGNED у нераспределённого, SITE_CHANGED
// при переносе. Та же площадка — без изменений и без события.
//
// Площадка проверяется до транзакции (GetSite): между проверкой и
// записью её могли начать удалять — тогда ссылка указывает на удалённую
// площадку, и устройство трактуется как нераспределённое (06, раздел
// 4.1.1, п. 3: потеря ссылки сужает доступ, а не расширяет).
func (m *Manager) AssignSite(ctx context.Context, req port.AssignDeviceToSiteRequest) (domain.Device, error) {
	if req.TenantID == uuid.Nil || req.DeviceID == uuid.Nil {
		return domain.Device{}, apperr.Wrap(apperr.NotFound, domain.ErrDeviceNotFound)
	}
	if err := m.checkSite(ctx, req.TenantID, req.SiteID); err != nil {
		return domain.Device{}, err
	}
	return m.setSite(ctx, req.TenantID, req.DeviceID, req.SiteID, req.ChangedByUserID)
}

// DetachSite открепляет устройство (port.DeviceRegistry.DetachDeviceFromSite;
// FR-54): событие SITE_DETACHED и удаление отношения device:D#site;
// нераспределённое — без изменений.
func (m *Manager) DetachSite(ctx context.Context, req port.DetachDeviceFromSiteRequest) (domain.Device, error) {
	if req.TenantID == uuid.Nil || req.DeviceID == uuid.Nil {
		return domain.Device{}, apperr.Wrap(apperr.NotFound, domain.ErrDeviceNotFound)
	}
	return m.setSite(ctx, req.TenantID, req.DeviceID, uuid.Nil, req.ChangedByUserID)
}

// setSite — общая часть закрепления и открепления; by — пользователь,
// субъект записи журнала действий организации (R2.7.1).
func (m *Manager) setSite(ctx context.Context, tenantID, deviceID, siteID, by uuid.UUID) (domain.Device, error) {
	now := m.clock.Now()
	var d domain.Device
	err := m.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		before, err := m.repo.SetSite(ctx, tx, deviceID, siteID)
		if err != nil {
			return err
		}
		d = before
		d.SiteID = siteID
		if before.SiteID == siteID {
			return nil
		}
		kind := port.BindingSiteAssigned
		if siteID == uuid.Nil {
			kind = port.BindingSiteDetached
			err = m.relations.DetachDeviceSite(ctx, tx, tenantID, deviceID)
		} else {
			if before.SiteID != uuid.Nil {
				kind = port.BindingSiteChanged
			}
			err = m.relations.SetDeviceSite(ctx, tx, tenantID, deviceID, siteID)
		}
		if err != nil {
			return err
		}
		ev := port.DeviceBindingChanged{
			DeviceID: deviceID, ChangeKind: kind, PreviousTenantID: &tenantID, CurrentTenantID: &tenantID,
			BindingGeneration: before.BindingGeneration, ChangedAt: msgbus.At(now),
		}
		if before.SiteID != uuid.Nil {
			prev := before.SiteID
			ev.PreviousSiteID = &prev
		}
		if siteID != uuid.Nil {
			cur := siteID
			ev.CurrentSiteID = &cur
		}
		if err := publish(ctx, tx, m.events, ev, tenantID, now); err != nil {
			return err
		}
		// Журнал действий организации (FR-35a, R2.7.1): площадка записи —
		// новая площадка устройства; открепление — без площадки.
		return adminport.PublishActivity(ctx, tx, m.events, adminport.UserActivity(tenantID, by,
			adminport.ActivityDeviceSiteChanged, adminport.TargetDevice, deviceID.String(), siteID, now))
	})
	if errors.Is(err, domain.ErrDeviceNotFound) {
		return domain.Device{}, apperr.Wrap(apperr.NotFound, err)
	}
	if err != nil {
		return domain.Device{}, fmt.Errorf("device: площадка устройства: %w", err)
	}
	return d, nil
}

// Unbind отвязывает устройство (port.DeviceRegistry.UnbindDevice; C4 L4
// 10f/08, unbindFlow; FR-14b, US-306) — одна транзакция:
//
//  1. под ролью alveola_platform_admin (И-2) функция devices.unbind
//     сверяет организацию (из контекста запроса — с текущей организацией
//     устройства и с контекстом транзакции), снимает организацию,
//     площадку и помещение, увеличивает номер привязки и записывает
//     имитовставку НОВОГО кода — прежний код недействителен;
//  2. роль возвращается к рабочей, и в devices.outbox записываются
//     device.binding.changed (UNBOUND) от имени прежней организации с
//     признаком certificate_revoked = true и удаление отношений
//     device#organization и device#site движка авторизации (R1.3.2).
//
// Новый код возвращается вызывающему (10f/08, newClaimCodeRule): код на
// корпусе после отвязки недействителен, и без нового устройство нельзя
// было бы привязать заново.
//
// Отвязка отзывает сертификаты устройства (FR-17a; 10f/08,
// outboxForRevocationRule; R1.1.5) — через исходящую таблицу: событие с
// certificate_revoked = true фиксируется вместе с отвязкой, а отзыв
// (список отзыва, запрет идентификатора клиента, разрыв сессии) выполняет
// модуль device/provisioning, получив событие (adapter/bus.Revocations).
// Вызов отзыва здесь, после фиксации, — двойная запись: отказ процесса
// между фиксацией и вызовом оставил бы отвязанное устройство подключённым.
func (m *Manager) Unbind(ctx context.Context, req port.UnbindDeviceRequest) (domain.Device, domain.ClaimCode, error) {
	if req.TenantID == uuid.Nil || req.DeviceID == uuid.Nil {
		return domain.Device{}, "", apperr.Wrap(apperr.NotFound, domain.ErrDeviceNotFound)
	}
	code, err := domain.GenerateClaimCode(m.random)
	if err != nil {
		return domain.Device{}, "", err
	}
	mac := m.mac.Sum(domain.ClaimMessage(req.DeviceID, code))
	now := m.clock.Now()
	var d domain.Device
	// И-2 tenant-isolation.md: отвязка функцией devices.unbind с
	// организацией из проверенного контекста запроса.
	err = m.pool.InSystemTenantTx(ctx, pg.RolePlatformAdmin, req.TenantID, func(tx pgx.Tx) error {
		old, err := m.repo.Unbind(ctx, tx, req.DeviceID, req.TenantID, mac, now)
		if err != nil {
			return err
		}
		if err := pg.LeaveSystemRole(ctx, tx); err != nil {
			return err
		}
		d = domain.Unbound(old, now)
		if err := m.relations.UnbindDevice(ctx, tx, req.TenantID, d.ID); err != nil {
			return err
		}
		ev := port.DeviceBindingChanged{
			DeviceID:          d.ID,
			ChangeKind:        port.BindingUnbound,
			PreviousTenantID:  &old.TenantID,
			BindingGeneration: d.BindingGeneration,
			// Отвязка отзывает сертификаты: событие — команда отзыва
			// для device/provisioning (FR-17a, R1.1.5).
			CertificateRevoked: true,
			ChangedAt:          msgbus.At(now),
		}
		if old.SiteID != uuid.Nil {
			ev.PreviousSiteID = &old.SiteID
		}
		if err := publish(ctx, tx, m.events, ev, req.TenantID, now); err != nil {
			return err
		}
		// Журнал действий организации (FR-35a, R2.7.1): площадка записи —
		// площадка устройства до отвязки. Отвязка без пользователя (шаг
		// саги удаления данных) в журнал не пишется.
		return adminport.PublishActivity(ctx, tx, m.events, adminport.UserActivity(req.TenantID, req.RequestedBy,
			adminport.ActivityDeviceUnbound, adminport.TargetDevice, d.ID.String(), old.SiteID, now))
	})
	if errors.Is(err, domain.ErrDeviceNotFound) {
		return domain.Device{}, "", apperr.Wrap(apperr.NotFound, err)
	}
	if err != nil {
		return domain.Device{}, "", fmt.Errorf("device: отвязка устройства: %w", err)
	}
	return d, code, nil
}

// Block блокирует скомпрометированное устройство организации tenantID в
// момент at (R1.6.2; T-18c): организация отозвала его сертификат с
// причиной COMPROMISED (событие device.certificate.revoked). Одна
// транзакция, как у отвязки:
//
//  1. под ролью alveola_platform_admin (И-2) функция devices.block
//     сверяет организацию, снимает организацию, площадку и помещение,
//     переводит устройство в BLOCKED и увеличивает номер привязки;
//  2. роль возвращается к рабочей, и в devices.outbox записываются
//     device.binding.changed (UNBOUND) от имени прежней организации и
//     удаление отношений устройства движка авторизации.
//
// Для потребителей смены привязки блокировка — отвязка: Device Runtime
// снимает устройство с наблюдения (DEVICE_UNBOUND), Monitoring & Rules
// закрывает его тревоги, кэши разрешения и решений сбрасываются.
// certificate_revoked = true: сертификаты уже отозваны (с причиной
// COMPROMISED — по ней работает перечень запрещённых заводских
// сертификатов), повторный отзыв с причиной UNBOUND находит пустой набор
// и только повторяет шаги брокера. Устройство уже заблокировано,
// отвязано или перепривязано — ничего не делается, false: повтор события
// безопасен.
func (m *Manager) Block(ctx context.Context, tenantID, deviceID uuid.UUID, at time.Time) (bool, error) {
	blocked := false
	// И-2 tenant-isolation.md: блокировка функцией devices.block с
	// организацией события отзыва.
	err := m.pool.InSystemTenantTx(ctx, pg.RolePlatformAdmin, tenantID, func(tx pgx.Tx) error {
		old, err := m.repo.Block(ctx, tx, deviceID, tenantID, at)
		if errors.Is(err, domain.ErrDeviceNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := pg.LeaveSystemRole(ctx, tx); err != nil {
			return err
		}
		d := domain.Blocked(old, at)
		if err := m.relations.UnbindDevice(ctx, tx, tenantID, d.ID); err != nil {
			return err
		}
		ev := port.DeviceBindingChanged{
			DeviceID:           d.ID,
			ChangeKind:         port.BindingUnbound,
			PreviousTenantID:   &old.TenantID,
			BindingGeneration:  d.BindingGeneration,
			CertificateRevoked: true,
			ChangedAt:          msgbus.At(at),
		}
		if old.SiteID != uuid.Nil {
			ev.PreviousSiteID = &old.SiteID
		}
		blocked = true
		return publish(ctx, tx, m.events, ev, tenantID, at)
	})
	if err != nil {
		return false, fmt.Errorf("device: блокировка устройства: %w", err)
	}
	return blocked, nil
}

// Rebinding — параметры функции devices.rebind.
type Rebinding struct {
	DeviceID, From, To uuid.UUID
	// TenantStatus, RetentionDays — копия статуса и срок хранения ЦЕЛЕВОЙ
	// организации (И-4, Р-7).
	TenantStatus  domain.TenantStatus
	RetentionDays int32
	CodeMAC       []byte
	At            time.Time
}

// Ошибки принудительной перепривязки.
var (
	// ErrSameTenant — целевая организация совпадает с прежней.
	ErrSameTenant = errors.New("device: целевая организация совпадает с текущей")
)

// ForceRebind — принудительная перепривязка устройства к другой
// организации поддержкой (port.DeviceRegistry.ForceRebindDevice; FR-34,
// US-702; C4 L4 10f/12, rebindFlow) — одна транзакция в контексте ЦЕЛЕВОЙ
// организации:
//
//  1. ролью привязки (И-1) — предел устройств целевой организации под её
//     консультативной блокировкой (FR-15: перепривязка — тоже привязка);
//  2. ролью поддержки (И-2) — функция devices.rebind: сверка ОЖИДАЕМОЙ
//     прежней организации с текущей (FR-34), организация, копия статуса и
//     срок хранения целевой, очистка площадки и помещения прежнего
//     владельца (10f/12, siteResetRule), номер привязки + 1 и новый код
//     (FR-14b: прежний известен прежнему владельцу);
//  3. рабочей ролью с контекстом целевой организации — отношения движка
//     авторизации (организация устройства — целевая, площадки нет) и
//     device.binding.changed (FORCE_REBOUND) с прежней и целевой
//     организацией и признаком certificate_revoked = true: отзыв
//     операционных сертификатов с причиной REBOUND, запрет идентификатора
//     клиента и разрыв сессии выполняет device/provisioning по событию
//     (R1.1.5, FR-17a), Device Runtime закрывает состояние связи и тревоги
//     прежней организации (DEVICE_UNBOUND).
//
// Новый сертификат платформа не выпускает (10f/12, reissueRule): закрытый
// ключ рождается на устройстве, и после отзыва оно проходит первичный
// выпуск заново по заводскому сертификату — разрешённый для устройства,
// последний сертификат которого отозван перепривязкой (R1.4.5).
// Возвращает устройство после перепривязки и новый код. Устройство не
// привязано к ожидаемой организации либо его нет — apperr.NotFound;
// целевая организация не принимает устройств — apperr.Conflict; предел
// её устройств исчерпан — apperr.QuotaExceeded.
func (m *Manager) ForceRebind(ctx context.Context, req port.ForceRebindDeviceRequest) (domain.Device, domain.ClaimCode, error) {
	if req.DeviceID == uuid.Nil || req.FromTenantID == uuid.Nil || req.ToTenantID == uuid.Nil {
		return domain.Device{}, "", apperr.Wrap(apperr.NotFound, domain.ErrDeviceNotFound)
	}
	if req.FromTenantID == req.ToTenantID {
		return domain.Device{}, "", &apperr.Error{Kind: apperr.Invalid, Err: ErrSameTenant, Violations: []apperr.Violation{{
			Pointer: "/newOrgId", Detail: "устройство уже привязано к этой организации", Code: "same-organization",
		}}}
	}
	tenant, err := m.tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: req.ToTenantID})
	if err != nil {
		return domain.Device{}, "", err
	}
	status := domain.TenantStatus(tenant.Tenant.Status)
	if !status.AcceptsDevices() {
		return domain.Device{}, "", apperr.Explained(apperr.Conflict, domain.ErrTenantNotOperational, refusal(status))
	}
	limits, err := m.tenants.GetPlanLimits(ctx, tenantport.GetPlanLimitsRequest{TenantID: req.ToTenantID})
	if err != nil {
		return domain.Device{}, "", err
	}
	code, err := domain.GenerateClaimCode(m.random)
	if err != nil {
		return domain.Device{}, "", err
	}
	now := m.clock.Now()
	rb := Rebinding{DeviceID: req.DeviceID, From: req.FromTenantID, To: req.ToTenantID, TenantStatus: status,
		RetentionDays: limits.HistoryRetentionDays, CodeMAC: m.mac.Sum(domain.ClaimMessage(req.DeviceID, code)), At: now}
	var d domain.Device
	// И-1, И-2 tenant-isolation.md: предел устройств целевой организации и
	// перепривязка функцией devices.rebind в контексте целевой организации.
	err = m.pool.InSystemTenantTx(ctx, pg.RoleBinder, req.ToTenantID, func(tx pgx.Tx) error {
		used, err := devicequota.Check(ctx, tx, m.repo, req.ToTenantID, limits.DeviceLimit)
		if err != nil {
			return err
		}
		if err := pg.EnterSystemRole(ctx, tx, pg.RolePlatformAdmin); err != nil {
			return err
		}
		old, err := m.repo.Rebind(ctx, tx, rb)
		if err != nil {
			return err
		}
		if err := pg.LeaveSystemRole(ctx, tx); err != nil {
			return err
		}
		if d, err = m.repo.Get(ctx, tx, req.DeviceID); err != nil {
			return err
		}
		if err := m.relations.BindDevice(ctx, tx, req.ToTenantID, req.DeviceID); err != nil {
			return err
		}
		if err := m.relations.DetachDeviceSite(ctx, tx, req.ToTenantID, req.DeviceID); err != nil {
			return err
		}
		ev := port.DeviceBindingChanged{
			DeviceID: req.DeviceID, ChangeKind: port.BindingForceRebound,
			PreviousTenantID: &old.TenantID, CurrentTenantID: &d.TenantID,
			BindingGeneration: d.BindingGeneration,
			// Перепривязка отзывает сертификаты прежней привязки: событие —
			// команда отзыва с причиной REBOUND (FR-17a, R1.1.5).
			CertificateRevoked: true,
			ChangedAt:          msgbus.At(now),
		}
		if old.SiteID != uuid.Nil {
			ev.PreviousSiteID = &old.SiteID
		}
		if err := publish(ctx, tx, m.events, ev, req.ToTenantID, now); err != nil {
			return err
		}
		return publishThreshold(ctx, tx, m.events, req.ToTenantID, used, limits.DeviceLimit, now)
	})
	switch {
	case errors.Is(err, domain.ErrDeviceNotFound):
		return domain.Device{}, "", apperr.Wrap(apperr.NotFound, err)
	case apperr.Is(err, apperr.QuotaExceeded):
		return domain.Device{}, "", err
	case err != nil:
		return domain.Device{}, "", fmt.Errorf("device: принудительная перепривязка: %w", err)
	}
	return d, code, nil
}

// ResetClaimCode — снятие блокировки попыток и перевыпуск кода
// непривязанного устройства (device_identity.proto,
// DeviceProvisioningService.ResetClaimCode; FR-14a, FR-14b): «ручное
// снятие сохраняется как дополнительная возможность для законного
// владельца» (10f/07, timedLockRule) и выпуск кода взамен утерянного.
// Операция поддержки: служебная подкоманда alveola device
// reset-claim-code (R0) и порт — консоль поддержки (ResetClaimCode, R1.4.4).
// Привязанное и несуществующее устройство — apperr.NotFound: привязанное
// сначала отвязывают.
func (m *Manager) ResetClaimCode(ctx context.Context, deviceID uuid.UUID) (domain.ClaimCode, error) {
	code, err := domain.GenerateClaimCode(m.random)
	if err != nil {
		return "", err
	}
	mac := m.mac.Sum(domain.ClaimMessage(deviceID, code))
	now := m.clock.Now()
	// И-1 tenant-isolation.md: код непривязанного устройства — без
	// контекста организации, у устройства её нет.
	err = m.pool.InSystemTx(ctx, pg.RoleBinder, func(tx pgx.Tx) error {
		return m.repo.ReissueClaim(ctx, tx, deviceID, mac, now)
	})
	if errors.Is(err, domain.ErrDeviceNotFound) {
		return "", apperr.Wrap(apperr.NotFound, err)
	}
	if err != nil {
		return "", fmt.Errorf("device: перевыпуск кода привязки: %w", err)
	}
	return code, nil
}

// ResetAttempts снимает блокировку попыток привязки организации
// tenantID по измерению «организация» (консоль поддержки, FR-14a; R1.4.4):
// организация, ошибившаяся кодом пять раз, привязывает устройства снова,
// не дожидаясь 15 минут. Счёт устройства снимает ResetClaimCode.
func (m *Manager) ResetAttempts(ctx context.Context, tenantID uuid.UUID) error {
	return m.limiter.ResetTenant(ctx, tenantID)
}

// verify находит непривязанное устройство по серийному номеру и сверяет
// имитовставку кода. Любая причина отказа — domain.ErrClaimRejected, а
// работа одинакова: имитовставка вычисляется и сравнивается всегда.
func (m *Manager) verify(ctx context.Context, tx pgx.Tx, serial string, code domain.ClaimCode) (domain.Claim, error) {
	claim, err := m.repo.FindClaim(ctx, tx, serial)
	found := err == nil
	if err != nil && !errors.Is(err, domain.ErrDeviceNotFound) {
		return domain.Claim{}, err
	}
	stored := claim.CodeMAC
	if stored == nil {
		stored = dummyMAC
	}
	match := m.mac.Equal(m.mac.Sum(domain.ClaimMessage(claim.DeviceID, code)), stored)
	if !found || claim.CodeMAC == nil || !match {
		return domain.Claim{}, domain.ErrClaimRejected
	}
	return claim, nil
}

// equalize добивает длительность отказа до нижней границы.
func (m *Manager) equalize(ctx context.Context, start time.Time) {
	if rest := m.floor - m.clock.Now().Sub(start); rest > 0 {
		m.wait(ctx, rest)
	}
}

// refusal — пояснение отказа организации, не принимающей устройств
// (apperr.Explained): что сделать, чтобы привязка стала возможной.
func refusal(s domain.TenantStatus) string {
	if s == "PENDING_VERIFICATION" {
		return "Подтвердите адрес электронной почты владельца организации: до подтверждения устройства не привязываются."
	}
	if s == domain.TenantStatusPendingPayment {
		return "Пробный период завершён: новые устройства привязываются после оплаты подписки."
	}
	return "Обслуживание организации приостановлено: новые устройства не привязываются."
}

// publish записывает событие смены привязки в исходящую таблицу в
// транзакции tx: ключ партиционирования — device_id (06-data-contracts.md,
// раздел 3: порядок смен привязки одного устройства сохраняется и при
// переходе между организациями).
func publish(ctx context.Context, tx pgx.Tx, events msgbus.Publisher, ev port.DeviceBindingChanged,
	tenantID uuid.UUID, at time.Time) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("device: тело события: %w", err)
	}
	return events.Publish(ctx, tx, msgbus.Event{
		Topic:      port.TopicDeviceBindingChanged,
		Type:       port.EventTypeDeviceBindingChanged,
		TenantID:   tenantID,
		Key:        ev.DeviceID.String(),
		Payload:    payload,
		OccurredAt: at,
	})
}

// publishThreshold публикует usage.threshold.reached ресурса devices в
// транзакции tx, если привязка перевела занятое used (до привязки) через
// порог предупреждения предела limit (FR-12, R1.6.5): письмо владельцам
// отправит Notifications. Иначе ничего не делает.
func publishThreshold(ctx context.Context, tx pgx.Tx, events msgbus.Publisher, tenantID uuid.UUID, used, limit int32,
	at time.Time) error {
	if !tenantport.WarningCrossed(used, limit) {
		return nil
	}
	payload, err := json.Marshal(tenantport.UsageThresholdReached{TenantID: tenantID,
		Resource: tenantport.UsageResourceDevices, Current: used + 1, Limit: limit, ReachedAt: msgbus.At(at)})
	if err != nil {
		return fmt.Errorf("device: тело события порога: %w", err)
	}
	return events.Publish(ctx, tx, msgbus.Event{
		Topic: tenantport.TopicUsageThresholdReached, Type: tenantport.EventTypeUsageThresholdReached,
		TenantID: tenantID, Key: msgbus.PartitionKey(tenantID, uuid.Nil), Payload: payload, OccurredAt: at,
	})
}
