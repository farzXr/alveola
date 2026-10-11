// Package alertquery — чтение тревог организации (метод ListAlerts порта
// Monitoring & Rules; C4 L4 10c/12-alert-repository.puml).
package alertquery

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	domainalerts "alveola/internal/monitoring/domain/alerts"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/pg"
)

// Repository — выборка тревог в транзакции с контекстом организации
// (adapter/repo).
type Repository interface {
	// ListAlerts — тревоги организации контекста транзакции с
	// идентификатором больше after (uuid.Nil — с начала), в порядке
	// идентификаторов, не больше limit; deviceID uuid.Nil и пустой
	// states — без фильтра.
	ListAlerts(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, states []domainalerts.State, after uuid.UUID,
		limit int) ([]domainalerts.Alert, error)
}

// Service — чтение тревог.
type Service struct {
	pool *pg.Pool
	repo Repository
}

var _ port.MonitoringRules = (*Service)(nil)

// New собирает сервис.
func New(pool *pg.Pool, repo Repository) *Service { return &Service{pool: pool, repo: repo} }

var errBadCursor = errors.New("monitoring: курсор страницы тревог не разбирается")

// ListAlerts — тревоги организации req.TenantID постранично. Курсор —
// идентификатор последней тревоги страницы (keyset: страница не
// сдвигается от вставки новых тревог).
func (s *Service) ListAlerts(ctx context.Context, req port.ListAlertsRequest) (port.ListAlertsResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.ListAlertsResponse{}, apperr.New(apperr.Invalid, "monitoring: не задана организация")
	}
	limit := int(req.Page.Limit)
	switch {
	case limit == 0:
		limit = port.DefaultPageLimit
	case limit < 0 || limit > port.MaxPageLimit:
		return port.ListAlertsResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/page/limit", Detail: fmt.Sprintf("от 1 до %d", port.MaxPageLimit), Code: "out_of_range"})
	}
	after := uuid.Nil
	if req.Page.Cursor != "" {
		id, err := uuid.Parse(req.Page.Cursor)
		if err != nil {
			return port.ListAlertsResponse{}, apperr.Wrap(apperr.BadRequest, errBadCursor)
		}
		after = id
	}
	states := slices.Clone(req.States)
	var out port.ListAlertsResponse
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		// Лишняя строка — признак следующей страницы.
		alerts, err := s.repo.ListAlerts(ctx, tx, req.DeviceID, states, after, limit+1)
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
