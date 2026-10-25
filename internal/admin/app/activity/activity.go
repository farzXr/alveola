// Package activity — журнал действий внутри организации (FR-35a, US-705;
// admin.proto, RecordActivity и QueryActivityLog; C4 L4
// 10j/08-audit-repository.puml, таблица audit.activity_log; R2.7.1).
//
// Журнал — данные организации, а не журнал операторов: действия её
// участников и автоматики, без действий сотрудников платформы (их
// фиксирует журнал операторов, R1.4.2). Записи приходят событием
// activity.recorded из исходящих таблиц модулей-владельцев данных;
// хранятся по сроку истории тарифа организации и удаляются вместе с её
// данными.
package activity

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"alveola/internal/admin/domain"
	"alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	tenantport "alveola/internal/tenant/port"
)

// Repository — хранилище журнала (repo.Activity): рабочая роль в
// контексте организации записи.
type Repository interface {
	// Insert добавляет запись со сроком хранения expiresAt; запись с тем
	// же идентификатором уже есть — false без изменений.
	Insert(ctx context.Context, a domain.Activity, expiresAt, recordedAt time.Time) (bool, error)
	// Page — записи организации по отбору f, новые первыми, не больше
	// f.Limit.
	Page(ctx context.Context, f Filter) ([]domain.Activity, error)
	// SetRetention пересчитывает срок хранения всех записей организации:
	// occurred_at + days суток. Возвращает число изменённых записей.
	SetRetention(ctx context.Context, tenantID uuid.UUID, days int32) (int64, error)
}

// Filter — отбор страницы журнала организации.
type Filter struct {
	TenantID uuid.UUID
	// Actions — значения ActivityAction; пусто — все.
	Actions []string
	// ActorUserID — пользователь-субъект; uuid.Nil — все субъекты.
	ActorUserID uuid.UUID
	// From, To — [From, To); нулевая граница не задана.
	From, To time.Time
	// After — место последней записи предыдущей страницы.
	After *Position
	Limit int
}

// Position — место записи в порядке журнала (occurred_at, activity_id).
type Position struct {
	OccurredAt time.Time
	ID         uuid.UUID
}

// Размер страницы (alveola.common.v1.PageRequest).
const (
	defaultPageSize = 50
	maxPageSize     = 200
)

// errBadCursor — курсор страницы не выдан сервером.
var errBadCursor = errors.New("admin: неверный курсор страницы журнала организации")

// Service реализует port.ActivityLog внутри процесса (R0–R2) и
// пересчёт срока хранения при смене тарифа (подписчик
// tenant.status.changed).
type Service struct {
	repo    Repository
	tenants tenantport.Tenant
	clock   clock.Clock
	logger  *slog.Logger
}

var _ port.ActivityLog = (*Service)(nil)

// New собирает журнал над хранилищем и портом Tenant Management (статус
// организации и срок истории её тарифа).
func New(repo Repository, tenants tenantport.Tenant, clk clock.Clock, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{repo: repo, tenants: tenants, clock: clk, logger: logger}
}

// RecordActivity — port.ActivityLog. Срок хранения — момент действия
// плюс срок истории эффективного тарифа организации (GetPlanLimits, с
// учётом расширения; 06-data-contracts.md, раздел 4.2: «по сроку
// тарифа»).
//
// Организация не найдена (данные удалены) либо ожидает удаления — запись
// отбрасывается: удаление данных необратимо, а сага удаления стирает
// журнал организации шагом outbox (R1.5.3). Без этой проверки событие,
// доставленное после шага (повтор доставки, отложенный обработчик),
// вернуло бы в базу запись удалённой организации. Ожидающая удаления
// организация изменений не принимает, а события её автоматики во время
// удаления (закрытие тревог отвязанных устройств) ценности для журнала,
// который будет стёрт, не имеют.
func (s *Service) RecordActivity(ctx context.Context, req port.RecordActivityRequest) (port.RecordActivityResponse, error) {
	a := req.Entry
	a.ID = req.EventID
	if err := a.Validate(); err != nil {
		return port.RecordActivityResponse{}, apperr.Wrap(apperr.Invalid, err)
	}
	t, err := s.tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: a.TenantID})
	switch {
	case apperr.Is(err, apperr.NotFound):
		s.logger.InfoContext(ctx, "admin: запись журнала организации отброшена — организации нет",
			"tenant_id", a.TenantID, "activity_id", a.ID, "action", a.Action)
		return port.RecordActivityResponse{}, nil
	case err != nil:
		return port.RecordActivityResponse{}, fmt.Errorf("admin: организация записи журнала: %w", err)
	case t.Tenant.Status == tenantport.StatusPendingDeletion:
		s.logger.InfoContext(ctx, "admin: запись журнала организации отброшена — организация ожидает удаления",
			"tenant_id", a.TenantID, "activity_id", a.ID, "action", a.Action)
		return port.RecordActivityResponse{}, nil
	}
	limits, err := s.tenants.GetPlanLimits(ctx, tenantport.GetPlanLimitsRequest{TenantID: a.TenantID})
	if err != nil {
		return port.RecordActivityResponse{}, fmt.Errorf("admin: срок хранения журнала организации: %w", err)
	}
	a.OccurredAt = a.OccurredAt.UTC()
	inserted, err := s.repo.Insert(ctx, a, ExpiresAt(a.OccurredAt, limits.HistoryRetentionDays), s.clock.Now())
	if err != nil {
		return port.RecordActivityResponse{}, err
	}
	return port.RecordActivityResponse{Duplicate: !inserted}, nil
}

// ExpiresAt — конец срока хранения записи момента occurred при сроке
// истории days суток.
func ExpiresAt(occurred time.Time, days int32) time.Time {
	return occurred.UTC().Add(time.Duration(max(days, 0)) * 24 * time.Hour)
}

// QueryActivityLog — port.ActivityLog.
func (s *Service) QueryActivityLog(ctx context.Context, req port.QueryActivityLogRequest) (port.QueryActivityLogResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.QueryActivityLogResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
		})
	}
	f := Filter{TenantID: req.TenantID, ActorUserID: req.ActorUserID, From: req.Range.From, To: req.Range.To,
		Limit: int(req.Page.Limit)}
	for _, a := range req.Actions {
		if _, err := domain.ParseActivityAction(string(a)); err != nil {
			return port.QueryActivityLogResponse{}, apperr.InvalidInput(apperr.Violation{
				Pointer: "/actions", Detail: err.Error(), Code: "invalid-enum",
			})
		}
		f.Actions = append(f.Actions, string(a))
	}
	if f.Limit <= 0 {
		f.Limit = defaultPageSize
	}
	f.Limit = min(f.Limit, maxPageSize)
	if req.Page.Cursor != "" {
		// Чужой курсор — BadRequest, как у журнала операторов: у операции
		// listActivityLog ответа 422 нет.
		pos, err := decodeCursor(req.Page.Cursor)
		if err != nil {
			return port.QueryActivityLogResponse{}, apperr.Wrap(apperr.BadRequest, err)
		}
		f.After = &pos
	}
	probe := f
	probe.Limit = f.Limit + 1
	entries, err := s.repo.Page(ctx, probe)
	if err != nil {
		return port.QueryActivityLogResponse{}, err
	}
	out := port.QueryActivityLogResponse{}
	if len(entries) > f.Limit {
		entries = entries[:f.Limit]
		last := entries[len(entries)-1]
		out.Page.NextCursor = encodeCursor(Position{OccurredAt: last.OccurredAt, ID: last.ID})
	}
	out.Entries = entries
	return out, nil
}

// ApplyRetention приводит срок хранения записей организации tenantID к
// сроку истории её эффективного тарифа — по событию tenant.status.changed
// (единственное событие Tenant Management, несущее тариф; тот же путь,
// что у показаний, решение Р-7). Идемпотентно. Организации нет — нечего
// пересчитывать.
func (s *Service) ApplyRetention(ctx context.Context, tenantID uuid.UUID) error {
	limits, err := s.tenants.GetPlanLimits(ctx, tenantport.GetPlanLimitsRequest{TenantID: tenantID})
	if apperr.Is(err, apperr.NotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("admin: срок хранения журнала организации: %w", err)
	}
	n, err := s.repo.SetRetention(ctx, tenantID, limits.HistoryRetentionDays)
	if err != nil {
		return err
	}
	if n > 0 {
		s.logger.InfoContext(ctx, "admin: срок хранения журнала организации пересчитан",
			"tenant_id", tenantID, "retention_days", limits.HistoryRetentionDays, "affected_rows", n)
	}
	return nil
}

// encodeCursor — непрозрачный курсор: момент в наносекундах и
// идентификатор записи.
func encodeCursor(p Position) string {
	raw := fmt.Sprintf("%d|%s", p.OccurredAt.UnixNano(), p.ID)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(s string) (Position, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Position{}, errBadCursor
	}
	ns, id, ok := strings.Cut(string(raw), "|")
	if !ok {
		return Position{}, errBadCursor
	}
	var n int64
	if _, err := fmt.Sscan(ns, &n); err != nil {
		return Position{}, errBadCursor
	}
	activityID, err := uuid.Parse(id)
	if err != nil {
		return Position{}, errBadCursor
	}
	return Position{OccurredAt: time.Unix(0, n).UTC(), ID: activityID}, nil
}
