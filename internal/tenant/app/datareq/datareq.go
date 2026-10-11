// Package datareq — заявки организации на выгрузку и удаление данных
// (C4 L4 10e/11-data-request-manager.puml; tenant.proto, «Права субъекта
// данных»; FR-46, FR-47, FR-48, NFR-COMPL-1).
//
// Модуль владеет ЗАПИСЬЮ заявки, исполняет её планировщик (10e/11,
// asyncRule): синхронная выгрузка годовой истории упёрлась бы в предельное
// время ответа Gateway. Заявка и событие tenant.data-request.created
// пишутся одной транзакцией — по событию планировщик ставит задание в
// свою очередь. Заявки без задания поэтому не бывает: событие либо
// записано вместе с заявкой, либо нет ни того, ни другого.
package datareq

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// ErrActiveExists — исполняемая заявка того же вида уже есть (частичный
// UNIQUE data_requests_active_key): вставка параллельного запроса
// отвергнута, и вызывающий возвращает существующую.
var ErrActiveExists = errors.New("tenant: исполняемая заявка того же вида уже есть")

// Repository — хранилище заявок (adapter/repo.DataRequestRepo). Методы с
// транзакцией организации организацию аргументом не получают: она задана
// контекстом транзакции (10e/12, noTenantArgRule).
type Repository interface {
	// Insert добавляет заявку; ErrActiveExists — исполняемая того же вида
	// уже есть.
	Insert(ctx context.Context, tx pgx.Tx, r domain.DataRequest) error
	// Active — исполняемая заявка вида kind; ok = false — нет.
	Active(ctx context.Context, tx pgx.Tx, kind domain.DataRequestKind) (r domain.DataRequest, ok bool, err error)
	// Get — заявка организации; forUpdate — с блокировкой строки;
	// domain.ErrDataRequestNotFound — нет.
	Get(ctx context.Context, tx pgx.Tx, id uuid.UUID, forUpdate bool) (domain.DataRequest, error)
	// Update сохраняет состояние заявки.
	Update(ctx context.Context, tx pgx.Tx, r domain.DataRequest) error
	// List — заявки организации с идентификатором меньше before (uuid.Nil —
	// с начала), новые первыми, не больше limit.
	List(ctx context.Context, tx pgx.Tx, statuses []domain.DataRequestStatus, before uuid.UUID, limit int32) ([]domain.DataRequest, error)
	// Scan — незавершённые заявки всех организаций под ролью перебора
	// (И-6): только колонки состояния и сроков, после after в порядке
	// идентификатора.
	Scan(ctx context.Context, tx pgx.Tx, statuses []domain.DataRequestStatus, after uuid.UUID, limit int32) ([]domain.DataRequest, error)
}

// Service — заявки организации (port.DataRequests).
type Service struct {
	pool   *pg.Pool
	repo   Repository
	events msgbus.Publisher
	clock  clock.Clock
}

// New собирает сервис; events — публикатор tenants.outbox.
func New(pool *pg.Pool, repo Repository, events msgbus.Publisher, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, events: events, clock: clk}
}

// Пределы страницы перечня (как у прочих перечней порта).
const (
	defaultLimit = 50
	maxLimit     = 200
)

// openStatuses — незавершённые состояния: по умолчанию служебного перебора.
var openStatuses = []domain.DataRequestStatus{domain.DataRequestPending, domain.DataRequestInProgress, domain.DataRequestReady}

// RequestDataExport — port.DataRequests.
func (s *Service) RequestDataExport(ctx context.Context, req port.RequestDataExportRequest) (port.RequestDataExportResponse, error) {
	r, created, err := s.Request(ctx, req.TenantID, domain.DataRequestExport, req.RequestedByUserID, nil)
	if err != nil {
		return port.RequestDataExportResponse{}, err
	}
	return port.RequestDataExportResponse{Request: Info(r), Created: created}, nil
}

// Request создаёт заявку вида kind либо возвращает исполняемую того же
// вида (created = false). before — действие в той же транзакции до
// вставки (заявка на удаление переводит организацию в ожидание удаления,
// R1.5.3); nil — нет.
func (s *Service) Request(ctx context.Context, tenantID uuid.UUID, kind domain.DataRequestKind, by uuid.UUID,
	before func(ctx context.Context, tx pgx.Tx) error) (domain.DataRequest, bool, error) {
	if tenantID == uuid.Nil || by == uuid.Nil {
		return domain.DataRequest{}, false, apperr.New(apperr.Invalid, "tenant: заявке нужны организация и заявитель")
	}
	id, err := uuid.NewV7()
	if err != nil {
		return domain.DataRequest{}, false, fmt.Errorf("tenant: идентификатор заявки: %w", err)
	}
	now := s.clock.Now()
	var (
		out     domain.DataRequest
		created bool
	)
	insert := func(tx pgx.Tx) error {
		if existing, ok, err := s.repo.Active(ctx, tx, kind); err != nil || ok {
			out = existing
			return err
		}
		if before != nil {
			if err := before(ctx, tx); err != nil {
				return err
			}
		}
		r := domain.NewDataRequest(id, tenantID, kind, by, now)
		if err := s.repo.Insert(ctx, tx, r); err != nil {
			return err
		}
		if err := publishCreated(ctx, tx, s.events, r); err != nil {
			return err
		}
		out, created = r, true
		return nil
	}
	err = s.pool.InTenantTx(ctx, tenantID, insert)
	if errors.Is(err, ErrActiveExists) {
		// Параллельный запрос успел первым: вернуть его заявку.
		created = false
		err = s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
			existing, ok, err := s.repo.Active(ctx, tx, kind)
			if err == nil && !ok {
				err = ErrActiveExists
			}
			out = existing
			return err
		})
	}
	if err != nil {
		return domain.DataRequest{}, false, fmt.Errorf("tenant: заявка %s: %w", kind, err)
	}
	return out, created, nil
}

// publishCreated — событие tenant.data-request.created в той же транзакции,
// что заявка: по нему планировщик ставит задание.
func publishCreated(ctx context.Context, tx pgx.Tx, events msgbus.Publisher, r domain.DataRequest) error {
	payload, err := json.Marshal(port.DataRequestCreated{
		RequestID: r.ID, TenantID: r.TenantID, Kind: r.Kind,
		RequestedAt: msgbus.At(r.RequestedAt), DueAt: msgbus.At(r.DueAt),
	})
	if err != nil {
		return fmt.Errorf("tenant: тело события заявки: %w", err)
	}
	return events.Publish(ctx, tx, msgbus.Event{
		Topic: port.TopicDataRequestCreated, Type: port.EventTypeDataRequestCreated,
		TenantID: r.TenantID, Key: msgbus.PartitionKey(r.TenantID, uuid.Nil), Payload: payload, OccurredAt: r.RequestedAt,
	})
}

// GetDataRequest — port.DataRequests.
func (s *Service) GetDataRequest(ctx context.Context, req port.GetDataRequestRequest) (port.GetDataRequestResponse, error) {
	if req.TenantID == uuid.Nil || req.RequestID == uuid.Nil {
		return port.GetDataRequestResponse{}, notFound(domain.ErrDataRequestNotFound)
	}
	var r domain.DataRequest
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		r, err = s.repo.Get(ctx, tx, req.RequestID, false)
		return err
	})
	if err != nil {
		return port.GetDataRequestResponse{}, notFound(err)
	}
	return port.GetDataRequestResponse{Request: Info(r)}, nil
}

// ListDataRequests — port.DataRequests.
func (s *Service) ListDataRequests(ctx context.Context, req port.ListDataRequestsRequest) (port.ListDataRequestsResponse, error) {
	limit := req.Page.Limit
	switch {
	case limit <= 0:
		limit = defaultLimit
	case limit > maxLimit:
		limit = maxLimit
	}
	cursor, ok := decodeCursor(req.Page.Cursor)
	if !ok {
		// Неразбираемый курсор — пустая страница, как у прочих перечней
		// модуля (ListInvitations): курсор непрозрачен, и «неверного
		// курсора» клиент получить не мог.
		return port.ListDataRequestsResponse{}, nil
	}
	var rows []domain.DataRequest
	var err error
	if req.TenantID == uuid.Nil {
		statuses := req.Statuses
		if len(statuses) == 0 {
			statuses = openStatuses
		}
		// И-6 tenant-isolation.md: перебор незавершённых заявок всех
		// организаций планировщиком (наблюдатель сроков, подхват, истечение
		// архивов).
		err = s.pool.InSystemTx(ctx, pg.RoleTenantScanner, func(tx pgx.Tx) (err error) {
			rows, err = s.repo.Scan(ctx, tx, statuses, cursor, limit+1)
			return err
		})
	} else {
		err = s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
			rows, err = s.repo.List(ctx, tx, req.Statuses, cursor, limit+1)
			return err
		})
	}
	if err != nil {
		return port.ListDataRequestsResponse{}, fmt.Errorf("tenant: перечень заявок: %w", err)
	}
	var out port.ListDataRequestsResponse
	if len(rows) > int(limit) {
		rows = rows[:limit]
		out.Page.NextCursor = encodeCursor(rows[len(rows)-1].ID)
	}
	for _, r := range rows {
		out.Requests = append(out.Requests, Info(r))
	}
	return out, nil
}

// UpdateDataRequestStatus — port.DataRequests.
func (s *Service) UpdateDataRequestStatus(ctx context.Context, req port.UpdateDataRequestStatusRequest) (port.UpdateDataRequestStatusResponse, error) {
	if req.TenantID == uuid.Nil || req.RequestID == uuid.Nil {
		return port.UpdateDataRequestStatusResponse{}, notFound(domain.ErrDataRequestNotFound)
	}
	var r domain.DataRequest
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		r, err = s.repo.Get(ctx, tx, req.RequestID, true)
		if err != nil {
			return err
		}
		changed, err := r.Apply(domain.DataRequestUpdate{Status: req.Status, ExportURI: req.ExportURI,
			ExportExpiresAt: req.ExportExpiresAt, FailureReason: req.FailureReason}, s.clock.Now())
		if err != nil || !changed {
			return err
		}
		return s.repo.Update(ctx, tx, r)
	})
	switch {
	case errors.Is(err, domain.ErrDataRequestTransition):
		return port.UpdateDataRequestStatusResponse{}, apperr.Wrap(apperr.Conflict, err)
	case err != nil:
		return port.UpdateDataRequestStatusResponse{}, notFound(err)
	}
	return port.UpdateDataRequestStatusResponse{Request: Info(r)}, nil
}

// Info — заявка в типах порта.
func Info(r domain.DataRequest) port.DataRequestInfo {
	return port.DataRequestInfo{
		RequestID: r.ID, TenantID: r.TenantID, Kind: r.Kind, Status: r.Status,
		ExportURI: r.ExportURI, ExportExpiresAt: r.ExportExpiresAt,
		RequestedAt: r.RequestedAt, DueAt: r.DueAt, CompletedAt: r.CompletedAt,
		RequestedByUserID: r.RequestedBy, FailureReason: r.FailureReason,
	}
}

// notFound присваивает domain.ErrDataRequestNotFound вид apperr.NotFound.
func notFound(err error) error {
	if errors.Is(err, domain.ErrDataRequestNotFound) {
		return apperr.Wrap(apperr.NotFound, err)
	}
	return err
}

// encodeCursor — курсор перечня: идентификатор последней заявки страницы.
func encodeCursor(id uuid.UUID) string { return base64.RawURLEncoding.EncodeToString(id[:]) }

// decodeCursor — пустой курсор — с начала (uuid.Nil).
func decodeCursor(c string) (uuid.UUID, bool) {
	if c == "" {
		return uuid.Nil, true
	}
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil || len(raw) != 16 {
		return uuid.Nil, false
	}
	return uuid.UUID(raw), true
}
