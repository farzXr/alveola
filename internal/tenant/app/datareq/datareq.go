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
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	adminport "alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/app/tenants"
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
	// Active — исполняемая заявка вида kind субъекта subject (uuid.Nil —
	// заявка организации); ok = false — нет.
	Active(ctx context.Context, tx pgx.Tx, kind domain.DataRequestKind, subject uuid.UUID) (r domain.DataRequest, ok bool, err error)
	// Get — заявка организации; forUpdate — с блокировкой строки;
	// domain.ErrDataRequestNotFound — нет.
	Get(ctx context.Context, tx pgx.Tx, id uuid.UUID, forUpdate bool) (domain.DataRequest, error)
	// Update сохраняет состояние заявки.
	Update(ctx context.Context, tx pgx.Tx, r domain.DataRequest) error
	// List — заявки организации (не субъектов) с идентификатором меньше before (uuid.Nil —
	// с начала), новые первыми, не больше limit.
	List(ctx context.Context, tx pgx.Tx, statuses []domain.DataRequestStatus, before uuid.UUID, limit int32) ([]domain.DataRequest, error)
	// Scan — незавершённые заявки всех организаций под ролью перебора
	// (И-6): только колонки состояния и сроков, после after в порядке
	// идентификатора.
	Scan(ctx context.Context, tx pgx.Tx, statuses []domain.DataRequestStatus, after uuid.UUID, limit int32) ([]domain.DataRequest, error)
	// ScheduleTenantDeletion сохраняет переход организации контекста в
	// ожидание удаления (статус, срок удаления, окончание пробного периода).
	ScheduleTenantDeletion(ctx context.Context, tx pgx.Tx, t domain.Tenant) error
	// PurgeSites удаляет роли на площадках и площадки организации
	// контекста (роль alveola_tenants_eraser, И-25).
	PurgeSites(ctx context.Context, tx pgx.Tx) (int64, error)
	// PurgeOrganization удаляет приглашения, участников (с ролями на
	// площадках) и строку организации контекста (И-25).
	PurgeOrganization(ctx context.Context, tx pgx.Tx) (int64, error)
	// AnonymizeRequesters обезличивает заявителей заявок организации
	// контекста (рабочая роль).
	AnonymizeRequesters(ctx context.Context, tx pgx.Tx) error
}

// TenantReader — организация контекста транзакции
// (adapter/repo.TenantRepo).
type TenantReader interface {
	Current(ctx context.Context, tx pgx.Tx) (domain.Tenant, error)
}

// Service — заявки организации (port.DataRequests).
type Service struct {
	pool    *pg.Pool
	repo    Repository
	tenants TenantReader
	events  msgbus.Publisher
	clock   clock.Clock
}

// New собирает сервис; events — публикатор tenants.outbox, tenants —
// организация контекста (заявка на удаление сверяет её название и
// переводит в ожидание удаления).
func New(pool *pg.Pool, repo Repository, tenants TenantReader, events msgbus.Publisher, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, tenants: tenants, events: events, clock: clk}
}

// RequestDataDeletion — port.DataRequests (FR-47, R1.5.3).
func (s *Service) RequestDataDeletion(ctx context.Context, req port.RequestDataDeletionRequest) (port.RequestDataDeletionResponse, error) {
	now := s.clock.Now()
	r, created, err := s.Request(ctx, req.TenantID, domain.DataRequestDeletion, req.RequestedByUserID,
		func(ctx context.Context, tx pgx.Tx) error {
			t, err := s.tenants.Current(ctx, tx)
			if err != nil {
				return err
			}
			if t.Status == domain.StatusBlockedAdmin {
				return apperr.Wrap(apperr.TenantBlocked, errors.New("tenant: заблокированная организация удаление не запрашивает"))
			}
			if !strings.EqualFold(strings.TrimSpace(req.ConfirmationPhrase), strings.TrimSpace(t.Name)) {
				return &apperr.Error{Kind: apperr.Invalid, Err: domain.ErrConfirmationPhrase, Violations: []apperr.Violation{{
					Pointer: "/confirmationPhrase", Detail: "введите название организации", Code: "mismatch"}}}
			}
			previous := t.Status
			if !t.ScheduleDeletion(now.Add(domain.OrganizationRequestTerm), now) {
				return nil
			}
			if err := s.repo.ScheduleTenantDeletion(ctx, tx, t); err != nil {
				return err
			}
			return tenants.PublishStatusChanged(ctx, tx, s.events, t, previous, now)
		})
	if err != nil {
		return port.RequestDataDeletionResponse{}, unwrapRequest(err)
	}
	return port.RequestDataDeletionResponse{Request: Info(r), Created: created}, nil
}

// unwrapRequest — ошибка вида apperr из цепочки заявки (организации нет —
// NotFound).
func unwrapRequest(err error) error {
	if errors.Is(err, domain.ErrTenantNotFound) {
		return apperr.Wrap(apperr.NotFound, err)
	}
	return err
}

// PurgeTenantData — port.DataRequests (FR-47, R1.5.3). Строки удаляются
// без событий и записей отношений: организация удаляется целиком, её
// отношения в движке авторизации удаляет свой шаг саги, а исключать
// участников по одному (с письмами и событиями) некому и незачем.
// Обезличивание заявителей — той же частью ORGANIZATION: после неё
// пользователей организации нет.
func (s *Service) PurgeTenantData(ctx context.Context, req port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.PurgeTenantDataResponse{}, apperr.New(apperr.Invalid, "tenant: не задана организация")
	}
	var n int64
	// И-25 tenant-isolation.md: удаление данных организации по заявке.
	err := s.pool.InSystemTenantTx(ctx, pg.RoleTenantsEraser, req.TenantID, func(tx pgx.Tx) (err error) {
		switch req.Part {
		case port.PurgeSites:
			n, err = s.repo.PurgeSites(ctx, tx)
		case port.PurgeOrganization:
			if n, err = s.repo.PurgeOrganization(ctx, tx); err != nil {
				return err
			}
			if err := pg.LeaveSystemRole(ctx, tx); err != nil {
				return err
			}
			err = s.repo.AnonymizeRequesters(ctx, tx)
		default:
			err = apperr.New(apperr.Invalid, "tenant: неизвестная часть данных организации")
		}
		return err
	})
	if err != nil {
		return port.PurgeTenantDataResponse{}, fmt.Errorf("tenant: удаление данных организации (%s): %w", req.Part, err)
	}
	return port.PurgeTenantDataResponse{DeletedRows: n}, nil
}

// Пределы страницы перечня (как у прочих перечней порта).
const (
	defaultLimit = 50
	maxLimit     = 200
)

// openStatuses — незавершённые состояния: по умолчанию служебного перебора.
var openStatuses = []domain.DataRequestStatus{domain.DataRequestPending, domain.DataRequestInProgress, domain.DataRequestReady}

// ReplayDeletion — port.DataRequests (FR-47a, R1.5.4).
func (s *Service) ReplayDeletion(ctx context.Context, req port.ReplayDeletionRequest) (port.ReplayDeletionResponse, error) {
	if req.TenantID == uuid.Nil || req.RequestID == uuid.Nil {
		return port.ReplayDeletionResponse{}, apperr.New(apperr.Invalid, "tenant: повтору удаления нужны организация и заявка")
	}
	now := s.clock.Now()
	requestedAt := req.RequestedAt
	if requestedAt.IsZero() || requestedAt.After(now) {
		requestedAt = now
	}
	var (
		out     domain.DataRequest
		created bool
	)
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		if err := s.scheduleDeletion(ctx, tx, requestedAt.Add(domain.OrganizationRequestTerm), now); err != nil {
			return err
		}
		id := req.RequestID
		r, err := s.repo.Get(ctx, tx, req.RequestID, true)
		switch {
		case errors.Is(err, domain.ErrDataRequestNotFound):
		case err != nil:
			return err
		case r.Replay(now):
			out = r
			return s.repo.Update(ctx, tx, r)
		default:
			// Исполненная заявка: копия вернула то, что она удалила, —
			// нужна новая.
			if id, err = uuid.NewV7(); err != nil {
				return err
			}
		}
		if active, ok, err := s.repo.Active(ctx, tx, domain.DataRequestDeletion, uuid.Nil); err != nil || ok {
			if err != nil || !active.Replay(now) {
				out = active
				return err
			}
			out = active
			return s.repo.Update(ctx, tx, active)
		}
		r = domain.NewDataRequest(id, req.TenantID, domain.DataRequestDeletion, uuid.Nil, requestedAt)
		if err := s.repo.Insert(ctx, tx, r); err != nil {
			return err
		}
		out, created = r, true
		return publishCreated(ctx, tx, s.events, r)
	})
	if err != nil {
		return port.ReplayDeletionResponse{}, fmt.Errorf("tenant: повтор удаления организации %s: %w", req.TenantID, err)
	}
	return port.ReplayDeletionResponse{Request: Info(out), Created: created}, nil
}

// scheduleDeletion — организация контекста, если её строка есть, снова в
// ожидании удаления (с событием tenant.status.changed); строки нет —
// ничего.
func (s *Service) scheduleDeletion(ctx context.Context, tx pgx.Tx, at, now time.Time) error {
	t, err := s.tenants.Current(ctx, tx)
	if errors.Is(err, domain.ErrTenantNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	previous := t.Status
	if !t.ScheduleDeletion(at, now) {
		return nil
	}
	if err := s.repo.ScheduleTenantDeletion(ctx, tx, t); err != nil {
		return err
	}
	return tenants.PublishStatusChanged(ctx, tx, s.events, t, previous, now)
}

// Leaver — субъект покидает организацию в транзакции заявки на
// уничтожение его данных (members.Service.LeaveTx).
type Leaver func(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, now time.Time) error

// RequestSubjectExport — port.DataRequests (FR-48a, R1.5.5).
func (s *Service) RequestSubjectExport(ctx context.Context, req port.RequestSubjectRequest) (port.RequestSubjectResponse, error) {
	r, created, err := s.request(ctx, req.TenantID, domain.DataRequestExport, req.UserID, req.UserID, nil)
	if err != nil {
		return port.RequestSubjectResponse{}, err
	}
	return port.RequestSubjectResponse{Request: Info(r), Created: created}, nil
}

// RequestSubjectDeletion — port.DataRequests (FR-48a, R1.5.5): leave —
// выход субъекта из организации в той же транзакции.
func (s *Service) RequestSubjectDeletion(ctx context.Context, req port.RequestSubjectRequest, leave Leaver) (port.RequestSubjectResponse, error) {
	now := s.clock.Now()
	r, created, err := s.request(ctx, req.TenantID, domain.DataRequestDeletion, req.UserID, req.UserID,
		func(ctx context.Context, tx pgx.Tx) error { return leave(ctx, tx, req.TenantID, req.UserID, now) })
	if err != nil {
		return port.RequestSubjectResponse{}, err
	}
	return port.RequestSubjectResponse{Request: Info(r), Created: created}, nil
}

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
	return s.request(ctx, tenantID, kind, by, uuid.Nil, before)
}

// request — Request для заявки организации (subject = uuid.Nil) либо
// субъекта subject (R1.5.5): исполняемая заявка ищется среди заявок того
// же субъекта.
func (s *Service) request(ctx context.Context, tenantID uuid.UUID, kind domain.DataRequestKind, by, subject uuid.UUID,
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
		if existing, ok, err := s.repo.Active(ctx, tx, kind, subject); err != nil || ok {
			out = existing
			return err
		}
		if before != nil {
			if err := before(ctx, tx); err != nil {
				return err
			}
		}
		r := domain.NewDataRequest(id, tenantID, kind, by, now)
		if subject != uuid.Nil {
			r = domain.NewSubjectDataRequest(id, tenantID, kind, subject, now)
		}
		if err := s.repo.Insert(ctx, tx, r); err != nil {
			return err
		}
		if err := publishCreated(ctx, tx, s.events, r); err != nil {
			return err
		}
		// Журнал действий организации (FR-35a, R2.7.1): заявка
		// организации на выгрузку. Заявка субъекта о своих данных
		// (FR-48a) — его личное дело, а не действие в организации: в
		// журнал не пишется. Заявка организации на удаление тоже не
		// пишется: той же транзакцией организация переходит в
		// PENDING_DELETION, журнал такой организации записей не принимает
		// и стирается сагой удаления; след заявки — tenants.data_requests,
		// которая сохраняется.
		if subject == uuid.Nil && kind == domain.DataRequestExport {
			if err := adminport.PublishActivity(ctx, tx, s.events, adminport.UserActivity(tenantID, by,
				adminport.ActivityDataExportRequested, adminport.TargetDataRequest, r.ID.String(), uuid.Nil, now)); err != nil {
				return err
			}
		}
		out, created = r, true
		return nil
	}
	err = s.pool.InTenantTx(ctx, tenantID, insert)
	if errors.Is(err, ErrActiveExists) {
		// Параллельный запрос успел первым: вернуть его заявку.
		created = false
		err = s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
			existing, ok, err := s.repo.Active(ctx, tx, kind, subject)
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
			ExportExpiresAt: req.ExportExpiresAt, FailureReason: req.FailureReason, Steps: req.Steps}, s.clock.Now())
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
		RequestedByUserID: r.RequestedBy, FailureReason: r.FailureReason, Steps: r.Steps, SubjectUserID: r.SubjectUserID,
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
