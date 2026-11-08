// Package alertquery — чтение тревог организации (методы GetAlert и
// ListAlerts порта Monitoring & Rules; C4 L4 10c/12-alert-repository.puml).
package alertquery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	domainalerts "alveola/internal/monitoring/domain/alerts"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/pg"
)

// Filter — отбор тревог (10c/12, Filter). Пустые поля — без отбора.
type Filter struct {
	DeviceID uuid.UUID
	States   []domainalerts.State
	Kinds    []domainalerts.Kind
	// From, To — полуоткрытый интервал [From, To) по triggered_at;
	// нулевое — без границы.
	From, To time.Time
	// SiteIDs — площадки тревоги (снимок site_id); пусто — все.
	// IncludeUnassigned — при непустом SiteIDs ещё и тревоги без площадки.
	SiteIDs           []uuid.UUID
	IncludeUnassigned bool
	// Before — курсор: тревоги с идентификатором меньше (uuid.Nil — с
	// начала); Limit — не больше.
	Before uuid.UUID
	Limit  int
}

// Repository — выборка тревог в транзакции с контекстом организации
// (adapter/repo).
type Repository interface {
	// ListAlerts — тревоги организации контекста транзакции по фильтру,
	// новые первыми (по убыванию alert_id — UUIDv7).
	ListAlerts(ctx context.Context, tx pgx.Tx, f Filter) ([]domainalerts.Alert, error)
	// GetAlert — тревога организации контекста; нет — ErrAlertNotFound.
	GetAlert(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domainalerts.Alert, error)
	// PurgeTenant удаляет данные организации контекста транзакции в схеме
	// rules (роль alveola_rules_eraser, И-19): правила, тревоги, состояние
	// оценки, проекцию площадок устройств.
	PurgeTenant(ctx context.Context, tx pgx.Tx) (rules, alerts int64, err error)
}

// ErrAlertNotFound — тревоги нет или она другой организации
// (неразличимо, FR-51).
var ErrAlertNotFound = errors.New("monitoring: тревога не найдена")

// Service — чтение тревог.
type Service struct {
	pool *pg.Pool
	repo Repository
}

// New собирает сервис.
func New(pool *pg.Pool, repo Repository) *Service { return &Service{pool: pool, repo: repo} }

var (
	errBadCursor = errors.New("monitoring: курсор страницы тревог не разбирается")
	errNoTenant  = errors.New("monitoring: не задана организация")
)

// GetAlert — тревога организации req.TenantID. Чужая и несуществующая —
// apperr.NotFound.
func (s *Service) GetAlert(ctx context.Context, req port.GetAlertRequest) (port.GetAlertResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetAlertResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	var a domainalerts.Alert
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		a, err = s.repo.GetAlert(ctx, tx, req.AlertID)
		if errors.Is(err, ErrAlertNotFound) {
			return apperr.Wrap(apperr.NotFound, err)
		}
		return err
	})
	if err != nil {
		return port.GetAlertResponse{}, fmt.Errorf("monitoring: тревога: %w", err)
	}
	return port.GetAlertResponse{Alert: a}, nil
}

// ListAlerts — тревоги организации req.TenantID постранично, новые
// первыми (журнал тревог, FR-31). Курсор — идентификатор последней
// тревоги страницы (keyset: страница не сдвигается от вставки новых
// тревог).
func (s *Service) ListAlerts(ctx context.Context, req port.ListAlertsRequest) (port.ListAlertsResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.ListAlertsResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	limit := int(req.Page.Limit)
	switch {
	case limit == 0:
		limit = port.DefaultPageLimit
	case limit < 0 || limit > port.MaxPageLimit:
		return port.ListAlertsResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/page/limit", Detail: fmt.Sprintf("от 1 до %d", port.MaxPageLimit), Code: "out_of_range"})
	}
	if !req.Range.From.IsZero() && !req.Range.To.IsZero() && !req.Range.From.Before(req.Range.To) {
		return port.ListAlertsResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/range", Detail: "начало интервала раньше конца", Code: "out_of_range"})
	}
	f := Filter{
		DeviceID: req.DeviceID, States: slices.Clone(req.States), Kinds: slices.Clone(req.Kinds),
		From: req.Range.From, To: req.Range.To,
		SiteIDs: slices.Clone(req.SiteFilter.SiteIDs), IncludeUnassigned: req.SiteFilter.IncludeUnassigned,
		Limit: limit + 1,
	}
	if req.Page.Cursor != "" {
		id, err := uuid.Parse(req.Page.Cursor)
		if err != nil {
			return port.ListAlertsResponse{}, apperr.Wrap(apperr.BadRequest, errBadCursor)
		}
		f.Before = id
	}
	var out port.ListAlertsResponse
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		// Лишняя строка — признак следующей страницы.
		alerts, err := s.repo.ListAlerts(ctx, tx, f)
		if err != nil {
			return err
		}
		if len(alerts) > limit {
			alerts = alerts[:limit]
			out.Page.NextCursor = alerts[limit-1].ID.String()
		}
		out.Alerts = alerts
		return nil
	})
	if err != nil {
		return port.ListAlertsResponse{}, fmt.Errorf("monitoring: тревоги: %w", err)
	}
	return out, nil
}

// PurgeTenantData — port.MonitoringRules (FR-47, R1.5.3). Здесь, а не в
// rules.Manager, потому что сервис держит хранилище схемы целиком:
// удаляются и правила, и тревоги с состоянием оценки. Напоминания по
// удалённым тревогам (задания очереди rules) не отменяются: исполнитель
// напоминания не находит тревоги и завершается без письма (R0.7.4).
func (s *Service) PurgeTenantData(ctx context.Context, req port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.PurgeTenantDataResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	var out port.PurgeTenantDataResponse
	// И-19 tenant-isolation.md: удаление данных организации по заявке.
	err := s.pool.InSystemTenantTx(ctx, pg.RoleRulesEraser, req.TenantID, func(tx pgx.Tx) (err error) {
		out.DeletedRules, out.DeletedAlerts, err = s.repo.PurgeTenant(ctx, tx)
		return err
	})
	if err != nil {
		return port.PurgeTenantDataResponse{}, fmt.Errorf("monitoring: удаление данных организации: %w", err)
	}
	return out, nil
}
