// Package rules — пороговые правила организации (C4 L4
// 10c/02-rule-manager.puml): создание с проверкой принадлежности
// устройства и квоты, изменение, чтение, перечень, удаление и подсчёт
// для отчёта об использовании.
//
// Квота правил (FR-24, решение Р-11): предел отдаёт Tenant Management
// (GetPlanLimits), занятое считается здесь — правила лежат в схеме
// rules. Предел читается ДО транзакции (отказ соседнего модуля не держит
// блокировку на время его таймаута), подсчёт и вставка — в одной
// транзакции под консультативной блокировкой по устройству (10c/02,
// quotaFlow): раздельные проверка и запись допускают два правила сверх
// предела при параллельном создании.
package rules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	adminport "alveola/internal/admin/port"
	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/monitoring/domain"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	tenantport "alveola/internal/tenant/port"
)

// ListFilter — отбор перечня правил (adapter/repo): устройство
// (uuid.Nil — все), площадки (пусто — все), правила после курсора
// Before (uuid.Nil — с начала), не больше Limit, новые первыми.
type ListFilter struct {
	DeviceID uuid.UUID
	// SiteIDs — отбор по площадке в области действия (effectiveSiteId,
	// R1.3.7); пусто — без отбора.
	SiteIDs []uuid.UUID
	// IncludeUnassigned — при непустом SiteIDs ещё и правила
	// нераспределённых устройств.
	IncludeUnassigned bool
	Before            uuid.UUID
	Limit             int
}

// Repository — правила в транзакции с контекстом организации (исходящий
// порт; реализация — internal/monitoring/adapter/repo). Организация
// берётся из контекста транзакции, а не из аргументов (10c/12).
type Repository interface {
	// InsertRule добавляет правило.
	InsertRule(ctx context.Context, tx pgx.Tx, r domain.Rule) error
	// SetDeviceSite — проекция площадки устройства (R1.3.7): площадка,
	// прочитанная у Device Identity в момент at; более позднее событие
	// device.binding.changed её не уступит.
	SetDeviceSite(ctx context.Context, tx pgx.Tx, tenantID, deviceID, siteID uuid.UUID, at time.Time) (bool, error)
	// GetRule — не удалённое правило; forUpdate — с блокировкой строки до
	// конца транзакции. Нет — domain.ErrRuleNotFound.
	GetRule(ctx context.Context, tx pgx.Tx, id uuid.UUID, forUpdate bool) (domain.Rule, error)
	// UpdateRule записывает изменяемые поля правила и updated_at.
	UpdateRule(ctx context.Context, tx pgx.Tx, r domain.Rule) error
	// DeleteRule помечает правило удалённым; false — его нет.
	DeleteRule(ctx context.Context, tx pgx.Tx, id uuid.UUID, at time.Time) (bool, error)
	// ResetRuleStates удаляет состояние оценки правила на всех
	// устройствах (06-data-contracts.md, раздел 4.1.2: «удаление правила
	// удаляет и его состояние в той же транзакции»).
	ResetRuleStates(ctx context.Context, tx pgx.Tx, ruleID uuid.UUID) error
	// CountDeviceRules — не удалённые правила устройства: занятое квоты
	// (эффективный набор R0 — правила устройства; правила площадки — R1.3).
	CountDeviceRules(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (int, error)
	// ListRules — правила по фильтру.
	ListRules(ctx context.Context, tx pgx.Tx, f ListFilter) ([]domain.Rule, error)
	// RuleUsage — всего правил организации и наибольшее число правил на
	// одном устройстве.
	RuleUsage(ctx context.Context, tx pgx.Tx) (total, maxPerDevice int, err error)
}

// Devices — принадлежность устройства организации (порт Device Identity;
// 10c/02, ownershipRule — GetDeviceMetadata): чужое и несуществующее
// устройство — apperr.NotFound.
type Devices interface {
	GetDevice(ctx context.Context, req deviceport.GetDeviceRequest) (deviceport.GetDeviceResponse, error)
}

// Limits — пределы тарифа организации (порт Tenant Management,
// GetPlanLimits; решение Р-11).
type Limits interface {
	GetPlanLimits(ctx context.Context, req tenantport.GetPlanLimitsRequest) (tenantport.GetPlanLimitsResponse, error)
}

// AlertCloser — закрытие открытых тревог удалённого правила основанием
// RULE_DELETED в транзакции удаления (10c/09, ruleDeletedFlow; реализация
// — app/alerts.Service).
type AlertCloser interface {
	CloseRuleAlerts(ctx context.Context, tx pgx.Tx, ruleID uuid.UUID) error
}

// Manager — правила (10c/02, Manager).
type Manager struct {
	pool    *pg.Pool
	repo    Repository
	devices Devices
	limits  Limits
	alerts  AlertCloser
	clock   clock.Clock
	events  msgbus.Publisher
}

// SetEvents подключает публикатор rules.outbox для события
// usage.threshold.reached (R1.6.5): создание правила, переведшее занятое
// на устройстве через порог предупреждения, сообщает о нём владельцам.
// Без публикатора (экземпляр только для чтения, тесты правил) событие не
// пишется.
func (m *Manager) SetEvents(p msgbus.Publisher) { m.events = p }

// New собирает менеджер. devices, limits и alerts могут быть nil у
// экземпляра, который только читает и считает правила (отчёт об
// использовании модуля tenant: сам модуль tenant — источник пределов, и
// экземпляр с ним замкнул бы граф сборки в цикл); создание и удаление
// правила у такого экземпляра — apperr.Unavailable.
func New(pool *pg.Pool, repo Repository, devices Devices, limits Limits, alerts AlertCloser, clk clock.Clock) *Manager {
	return &Manager{pool: pool, repo: repo, devices: devices, limits: limits, alerts: alerts, clock: clk}
}

// Ошибки менеджера.
var (
	errNoTenant      = errors.New("monitoring: не задана организация")
	errNoCreate      = errors.New("monitoring: экземпляр без портов устройств и пределов не создаёт правил")
	errNoDelete      = errors.New("monitoring: экземпляр без жизненного цикла тревог не удаляет правил")
	errSiteScope     = errors.New("monitoring: правила площадки недоступны до появления площадок (R1.3)")
	errVersion       = errors.New("monitoring: версия правила не совпала с If-Match")
	errBadCursor     = errors.New("monitoring: курсор страницы правил не разбирается")
	errLimitsFailure = errors.New("monitoring: пределы тарифа недоступны")
)

// CreateRule — port.MonitoringRules (10c/02, порядок операций): инварианты
// → принадлежность устройства → предел тарифа → транзакция: блокировка
// устройства, подсчёт занятого, вставка.
func (m *Manager) CreateRule(ctx context.Context, req port.CreateRuleRequest) (port.CreateRuleResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.CreateRuleResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	if m.devices == nil || m.limits == nil {
		return port.CreateRuleResponse{}, apperr.Wrap(apperr.Unavailable, errNoCreate)
	}
	scope := req.Scope
	if scope == "" {
		scope = domain.ScopeDevice
	}
	if scope != domain.ScopeDevice {
		// Площадок до R1.3 нет: любая площадка — «не найдена», как чужая
		// (FR-51), а не «операция не поддерживается».
		return port.CreateRuleResponse{}, apperr.Wrap(apperr.NotFound, errSiteScope)
	}
	now := m.clock.Now().UTC().Truncate(time.Microsecond)
	id, err := uuid.NewV7()
	if err != nil {
		return port.CreateRuleResponse{}, fmt.Errorf("monitoring: идентификатор правила: %w", err)
	}
	rule := domain.Rule{
		ID: id, TenantID: req.TenantID, Scope: scope, DeviceID: req.DeviceID,
		Metric: req.Metric, Operator: req.Operator, Value: req.Value, Hysteresis: req.HysteresisValue,
		ForDuration: domain.DefaultForDuration, RepeatInterval: domain.DefaultRepeatInterval,
		Severity: req.Severity, Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	if req.ForDurationSec != nil {
		rule.ForDuration = time.Duration(*req.ForDurationSec) * time.Second
	}
	if req.RepeatIntervalSec != nil {
		rule.RepeatInterval = time.Duration(*req.RepeatIntervalSec) * time.Second
	}
	if rule.Severity == "" {
		rule.Severity = domain.DefaultSeverity
	}
	if err := invalid(rule); err != nil {
		return port.CreateRuleResponse{}, err
	}
	// Принадлежность устройства — вызовом владельца реестра: внешнего
	// ключа между схемами нет. Чужое и несуществующее — один ответ. Его
	// площадка — площадка правила в области действия (FR-57, R1.3.7) и
	// засев проекции rules.device_sites: устройство, закреплённое до
	// выката проекции, иначе оставалось бы «нераспределённым» для
	// перечня правил до следующего события смены площадки. Момент — до
	// чтения: событие, зафиксированное после него, проекцию перепишет.
	readAt := m.clock.Now()
	dev, err := m.devices.GetDevice(ctx, deviceport.GetDeviceRequest{DeviceID: req.DeviceID, TenantID: req.TenantID})
	if err != nil {
		return port.CreateRuleResponse{}, err
	}
	rule.EffectiveSiteID = dev.Device.SiteID
	limits, err := m.limits.GetPlanLimits(ctx, tenantport.GetPlanLimitsRequest{TenantID: req.TenantID})
	if err != nil {
		// Отказ источника пределов — отказ операции (503), а не «разрешить
		// по умолчанию»: иначе недоступность соседа — обход тарифа
		// (10c/02, quotaOwnershipRule).
		if apperr.KindOf(err) == apperr.Internal {
			return port.CreateRuleResponse{}, apperr.Wrap(apperr.Unavailable, errors.Join(errLimitsFailure, err))
		}
		return port.CreateRuleResponse{}, err
	}
	err = m.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		if err := pg.AdvisoryXactLock(ctx, tx, QuotaLockKey(req.TenantID, req.DeviceID)); err != nil {
			return err
		}
		used, err := m.repo.CountDeviceRules(ctx, tx, req.DeviceID)
		if err != nil {
			return err
		}
		if used+1 > int(limits.RulesPerDeviceLimit) {
			return Exceeded(int32(min(used, 1<<31-1)), limits.RulesPerDeviceLimit) // #nosec G115 -- ограничено сверху
		}
		if err := m.repo.InsertRule(ctx, tx, rule); err != nil {
			return err
		}
		if _, err = m.repo.SetDeviceSite(ctx, tx, req.TenantID, req.DeviceID, dev.Device.SiteID, readAt); err != nil {
			return err
		}
		if err := m.publishThreshold(ctx, tx, req.TenantID, req.DeviceID, used, limits.RulesPerDeviceLimit); err != nil {
			return err
		}
		if err := m.publishChanged(ctx, tx, rule, port.RuleCreated); err != nil {
			return err
		}
		// Журнал действий организации (FR-35a, R2.7.1): площадка записи —
		// площадка правила в области действия.
		return adminport.PublishActivity(ctx, tx, m.events, adminport.UserActivity(req.TenantID, req.CreatedByUserID,
			adminport.ActivityRuleCreated, adminport.TargetRule, rule.ID.String(), rule.EffectiveSiteID, now))
	})
	if err != nil {
		return port.CreateRuleResponse{}, fmt.Errorf("monitoring: создание правила: %w", err)
	}
	return port.CreateRuleResponse{Rule: ToPort(rule)}, nil
}

// publishThreshold публикует usage.threshold.reached ресурса rules в
// транзакции tx, если правило перевело занятое на устройстве deviceID
// (used — до создания) через порог предупреждения предела limit (FR-12,
// R1.6.5). Без публикатора и без пересечения ничего не делает.
func (m *Manager) publishThreshold(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, used int, limit int32) error {
	before := int32(min(used, 1<<31-2)) // #nosec G115 -- ограничено сверху
	if m.events == nil || !tenantport.WarningCrossed(before, limit) {
		return nil
	}
	at := m.clock.Now()
	device := deviceID
	payload, err := json.Marshal(tenantport.UsageThresholdReached{TenantID: tenantID,
		Resource: tenantport.UsageResourceRules, Current: before + 1, Limit: limit, DeviceID: &device,
		ReachedAt: msgbus.At(at)})
	if err != nil {
		return fmt.Errorf("monitoring: тело события порога: %w", err)
	}
	return m.events.Publish(ctx, tx, msgbus.Event{
		Topic: tenantport.TopicUsageThresholdReached, Type: tenantport.EventTypeUsageThresholdReached,
		TenantID: tenantID, Key: msgbus.PartitionKey(tenantID, uuid.Nil), Payload: payload, OccurredAt: at,
	})
}

// publishChanged публикует rules.changed в транзакции изменения правила
// (06-data-contracts.md, раздел 3.7f; R2.5.4): по нему Tenant Management
// ведёт проекцию занятого правилами. Момент изменения — UpdatedAt правила:
// проекция по нему отбрасывает опоздавшие события. Без публикатора
// ничего не делает.
func (m *Manager) publishChanged(ctx context.Context, tx pgx.Tx, r domain.Rule, change string) error {
	if m.events == nil {
		return nil
	}
	ev := port.RulesChanged{RuleID: r.ID, TenantID: r.TenantID, Change: change, Enabled: r.Enabled,
		ChangedAt: msgbus.At(r.UpdatedAt)}
	if r.DeviceID != uuid.Nil {
		d := r.DeviceID
		ev.DeviceID = &d
	}
	if r.SiteID != uuid.Nil {
		s := r.SiteID
		ev.SiteID = &s
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("monitoring: тело события изменения правила: %w", err)
	}
	return m.events.Publish(ctx, tx, msgbus.Event{
		Topic: port.TopicRulesChanged, Type: port.EventTypeRulesChanged, TenantID: r.TenantID,
		Key: msgbus.PartitionKey(r.TenantID, uuid.Nil), Payload: payload, OccurredAt: r.UpdatedAt,
	})
}

// UpdateRule — port.MonitoringRules: под блокировкой строки правила
// сверяется версия, применяются поля маски и проверяются инварианты
// нового состояния целиком (изменение одного порога может нарушить
// инвариант гистерезиса).
func (m *Manager) UpdateRule(ctx context.Context, req port.UpdateRuleRequest) (port.UpdateRuleResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.UpdateRuleResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	if len(req.UpdateMask) == 0 {
		return port.UpdateRuleResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/", Detail: "не указано ни одного изменяемого поля", Code: "required"})
	}
	var out domain.Rule
	err := m.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		rule, err := m.repo.GetRule(ctx, tx, req.RuleID, true)
		if err != nil {
			return notFound(err)
		}
		if req.IfMatch != "" && req.IfMatch != rule.ETag() {
			return apperr.Explained(apperr.PreconditionFailed, errVersion,
				"Правило изменено другим запросом: перечитайте его и повторите изменение.")
		}
		next, err := apply(rule, req.Rule, req.UpdateMask)
		if err != nil {
			return err
		}
		if err := invalid(next); err != nil {
			return err
		}
		next.UpdatedAt = m.clock.Now().UTC().Truncate(time.Microsecond)
		if err := m.repo.UpdateRule(ctx, tx, next); err != nil {
			return err
		}
		if err := m.publishChanged(ctx, tx, next, port.RuleUpdated); err != nil {
			return err
		}
		out = next
		// Журнал действий организации (FR-35a, R2.7.1).
		return adminport.PublishActivity(ctx, tx, m.events, adminport.UserActivity(req.TenantID, req.ChangedByUserID,
			adminport.ActivityRuleUpdated, adminport.TargetRule, next.ID.String(), next.EffectiveSiteID, next.UpdatedAt))
	})
	if err != nil {
		return port.UpdateRuleResponse{}, fmt.Errorf("monitoring: изменение правила: %w", err)
	}
	return port.UpdateRuleResponse{Rule: ToPort(out)}, nil
}

// apply — правило r с полями src из маски. Неизвестный путь —
// apperr.Invalid: молча пропущенное поле выглядело бы для клиента как
// применённое.
func apply(r domain.Rule, src port.ThresholdRule, mask []string) (domain.Rule, error) {
	for _, path := range mask {
		switch path {
		case port.FieldOperator:
			r.Operator = src.Operator
		case port.FieldValue:
			r.Value = src.Value
		case port.FieldHysteresisValue:
			if src.HysteresisValue != nil {
				h := *src.HysteresisValue
				r.Hysteresis = &h
			} else {
				r.Hysteresis = nil
			}
		case port.FieldForDurationSec:
			r.ForDuration = time.Duration(src.ForDurationSec) * time.Second
		case port.FieldRepeatIntervalSec:
			r.RepeatInterval = time.Duration(src.RepeatIntervalSec) * time.Second
		case port.FieldSeverity:
			r.Severity = src.Severity
		case port.FieldEnabled:
			r.Enabled = src.Enabled
		default:
			return r, apperr.InvalidInput(apperr.Violation{
				Pointer: "/update_mask", Detail: "поле " + path + " не изменяется", Code: "invalid-enum"})
		}
	}
	return r, nil
}

// GetRule — port.MonitoringRules.
func (m *Manager) GetRule(ctx context.Context, req port.GetRuleRequest) (port.GetRuleResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetRuleResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	var rule domain.Rule
	err := m.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		rule, err = m.repo.GetRule(ctx, tx, req.RuleID, false)
		return notFound(err)
	})
	if err != nil {
		return port.GetRuleResponse{}, fmt.Errorf("monitoring: правило: %w", err)
	}
	return port.GetRuleResponse{Rule: ToPort(rule)}, nil
}

// ListRules — port.MonitoringRules: keyset по rule_id в обратном порядке
// (UUIDv7 — новые первыми); курсор — идентификатор последнего правила
// страницы.
func (m *Manager) ListRules(ctx context.Context, req port.ListRulesRequest) (port.ListRulesResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.ListRulesResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	limit, err := pageLimit(req.Page.Limit)
	if err != nil {
		return port.ListRulesResponse{}, err
	}
	f := ListFilter{DeviceID: req.DeviceID, SiteIDs: slices.Clone(req.SiteIDs), IncludeUnassigned: req.IncludeUnassigned,
		Limit: limit + 1}
	if req.Page.Cursor != "" {
		if f.Before, err = uuid.Parse(req.Page.Cursor); err != nil {
			return port.ListRulesResponse{}, apperr.Wrap(apperr.BadRequest, errBadCursor)
		}
	}
	var out port.ListRulesResponse
	err = m.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		rules, err := m.repo.ListRules(ctx, tx, f)
		if err != nil {
			return err
		}
		// Лишняя строка — признак следующей страницы.
		if len(rules) > limit {
			rules = rules[:limit]
			out.Page.NextCursor = rules[limit-1].ID.String()
		}
		out.Rules = make([]port.ThresholdRule, 0, len(rules))
		for _, r := range rules {
			out.Rules = append(out.Rules, ToPort(r))
		}
		return nil
	})
	if err != nil {
		return port.ListRulesResponse{}, fmt.Errorf("monitoring: правила: %w", err)
	}
	return out, nil
}

// DeleteRule — port.MonitoringRules: мягкое удаление (06, раздел
// 4.1.1: журнал тревог ссылается на правило), удаление состояния оценки
// и закрытие открытых тревог правила основанием RULE_DELETED — в одной
// транзакции (06, раздел 4.1.1: «активные тревоги закрываются с
// resolution = RULE_DELETED»; R0.7.3).
func (m *Manager) DeleteRule(ctx context.Context, req port.DeleteRuleRequest) (port.DeleteRuleResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.DeleteRuleResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	if m.alerts == nil {
		return port.DeleteRuleResponse{}, apperr.Wrap(apperr.Unavailable, errNoDelete)
	}
	err := m.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		now := m.clock.Now().UTC()
		deleted, err := m.repo.DeleteRule(ctx, tx, req.RuleID, now)
		if err != nil {
			return err
		}
		if !deleted {
			return notFound(domain.ErrRuleNotFound)
		}
		if err := m.repo.ResetRuleStates(ctx, tx, req.RuleID); err != nil {
			return err
		}
		if err := m.alerts.CloseRuleAlerts(ctx, tx, req.RuleID); err != nil {
			return err
		}
		if err := m.publishChanged(ctx, tx, domain.Rule{ID: req.RuleID, TenantID: req.TenantID, UpdatedAt: now},
			port.RuleDeleted); err != nil {
			return err
		}
		// Журнал действий организации (FR-35a, R2.7.1). Площадки в записи
		// нет: удаление не читает правило.
		return adminport.PublishActivity(ctx, tx, m.events, adminport.UserActivity(req.TenantID, req.DeletedByUserID,
			adminport.ActivityRuleDeleted, adminport.TargetRule, req.RuleID.String(), uuid.Nil, now))
	})
	if err != nil {
		return port.DeleteRuleResponse{}, fmt.Errorf("monitoring: удаление правила: %w", err)
	}
	return port.DeleteRuleResponse{Deleted: true}, nil
}

// CountRules — port.MonitoringRules: отчёт справочный, без блокировок.
func (m *Manager) CountRules(ctx context.Context, req port.CountRulesRequest) (port.CountRulesResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.CountRulesResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	var total, maxPerDevice int
	err := m.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		total, maxPerDevice, err = m.repo.RuleUsage(ctx, tx)
		return err
	})
	if err != nil {
		return port.CountRulesResponse{}, fmt.Errorf("monitoring: подсчёт правил: %w", err)
	}
	return port.CountRulesResponse{
		TotalRuleCount:         int32(min(total, 1<<31-1)),        // #nosec G115 -- ограничено сверху
		MaxRulesOnSingleDevice: int32(min(maxPerDevice, 1<<31-1)), // #nosec G115 -- ограничено сверху
	}, nil
}

// ToPort — правило в сообщении порта (ThresholdRule).
func ToPort(r domain.Rule) port.ThresholdRule {
	out := port.ThresholdRule{
		RuleID: r.ID, TenantID: r.TenantID, DeviceID: r.DeviceID, Metric: r.Metric, Operator: r.Operator,
		Value: r.Value, Scope: r.Scope, SiteID: r.SiteID, EffectiveSiteID: r.EffectiveSiteID,
		ForDurationSec:    int32(r.ForDuration / time.Second),    // #nosec G115 -- не больше 86400 (Validate)
		RepeatIntervalSec: int32(r.RepeatInterval / time.Second), // #nosec G115 -- не больше MaxInt32 (Validate)
		Severity:          r.Severity, Enabled: r.Enabled, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		ETag: r.ETag(),
	}
	if r.Hysteresis != nil {
		h := *r.Hysteresis
		out.HysteresisValue = &h
	}
	return out
}

// QuotaLockKey — ключ консультативной блокировки квоты правил устройства
// deviceID организации tenantID (10c/02, quotaAtomicityRule: область —
// устройство, а не организация, — работа с разными устройствами одной
// организации в очередь не выстраивается).
func QuotaLockKey(tenantID, deviceID uuid.UUID) int64 {
	h := fnv.New64a()
	// Запись в хеш не отказывает (hash.Hash: «It never returns an error»).
	_, _ = h.Write([]byte("rules/quota/"))
	_, _ = h.Write(tenantID[:])
	_, _ = h.Write(deviceID[:])
	return int64(h.Sum64()) // #nosec G115 -- ключ блокировки, переполнение безразлично
}

// QuotaResource — ресурс квоты правил в ответе 429 (QuotaProblem).
const QuotaResource = "rules"

// Exceeded — отказ по исчерпанному пределу правил на устройство:
// apperr.QuotaExceeded (429 quota-exceeded) с занятым и пределом.
func Exceeded(used, limit int32) error {
	return apperr.OverQuota(apperr.Quota{Resource: QuotaResource, Current: used, Limit: limit},
		fmt.Errorf("monitoring: предел правил на устройство — занято %d из %d", used, limit),
		fmt.Sprintf("Достигнут предел тарифа: правил на устройство — %d из %d. Удалите ненужное правило или смените тариф.",
			used, limit))
}

// invalid — нарушения инвариантов правила как apperr.Invalid (422 с
// полями); nil — нарушений нет.
func invalid(r domain.Rule) error {
	vs := r.Validate()
	if len(vs) == 0 {
		return nil
	}
	out := make([]apperr.Violation, 0, len(vs))
	for _, v := range vs {
		out = append(out, apperr.Violation{Pointer: "/" + v.Field, Detail: v.Detail, Code: v.Code})
	}
	return apperr.InvalidInput(out...)
}

// notFound — отсутствие правила как apperr.NotFound.
func notFound(err error) error {
	if errors.Is(err, domain.ErrRuleNotFound) {
		return apperr.Wrap(apperr.NotFound, err)
	}
	return err
}

// pageLimit — размер страницы: 0 — по умолчанию, иначе 1…MaxPageLimit.
func pageLimit(l int32) (int, error) {
	switch {
	case l == 0:
		return port.DefaultPageLimit, nil
	case l < 0 || l > port.MaxPageLimit:
		return 0, apperr.InvalidInput(apperr.Violation{
			Pointer: "/page/limit", Detail: fmt.Sprintf("от 1 до %d", port.MaxPageLimit), Code: "out_of_range"})
	default:
		return int(l), nil
	}
}
