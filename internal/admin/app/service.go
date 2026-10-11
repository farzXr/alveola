package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"

	"alveola/internal/admin/app/audit"
	"alveola/internal/admin/domain"
	"alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	tenantport "alveola/internal/tenant/port"
)

// Deps — зависимости модуля admin.
type Deps struct {
	// Repo — вставка в журнал (repo.AuditRepo, роль alveola_audit_writer).
	Repo audit.Repository
	// Reader — чтение журнала (repo.AuditReader, роль alveola_audit_reader).
	Reader audit.Reader
	// Keys — ключи организаций (*crypto.TenantKeys).
	Keys audit.Sealer
	// Tenants — порт Tenant Management: название организации на момент
	// действия.
	Tenants tenantport.Tenant
	Clock   clock.Clock
	Logger  *slog.Logger
}

// Service реализует входящий порт port.PlatformAdmin внутри процесса
// (R0–R1): журнал операторов — audit.Writer и audit.QueryService.
type Service struct {
	writer *audit.Writer
	query  *audit.QueryService
}

var _ port.PlatformAdmin = (*Service)(nil)

// New собирает модуль.
func New(d Deps) *Service {
	return &Service{
		writer: audit.NewWriter(d.Repo, d.Reader, d.Keys, tenantNames{d.Tenants}, d.Clock),
		query:  audit.NewQueryService(d.Reader, d.Keys, d.Logger),
	}
}

// tenantNames — audit.TenantNames над портом Tenant Management.
type tenantNames struct{ tenants tenantport.Tenant }

func (n tenantNames) TenantName(ctx context.Context, tenantID uuid.UUID) (string, error) {
	resp, err := n.tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: tenantID})
	if err != nil {
		return "", err
	}
	return resp.Tenant.Name, nil
}

// RecordAdminAction — port.PlatformAdmin. Исход FAILED — отклонённая
// попытка (Writer.Rejected), SUCCEEDED — однофазное действие.
func (s *Service) RecordAdminAction(ctx context.Context, req port.RecordAdminActionRequest) (port.RecordAdminActionResponse, error) {
	in, err := intent(req.TenantID, req.Action, req.TargetType, req.TargetID, req.ReasonCode, nil, req.ReasonDetail)
	if err != nil {
		return port.RecordAdminActionResponse{}, err
	}
	actor, err := operator(req.Actor)
	if err != nil {
		return port.RecordAdminActionResponse{}, err
	}
	var id uuid.UUID
	switch req.Outcome {
	case port.OutcomeFailed:
		if len(req.AfterState) > 0 {
			return port.RecordAdminActionResponse{}, invalid("/after_state", "у отклонённой попытки нет состояния после")
		}
		id, err = s.writer.Rejected(ctx, actor, in)
	case port.OutcomeSucceeded:
		id, err = s.writer.Record(ctx, actor, in, audit.Result{Outcome: audit.OutcomeSucceeded, AfterState: req.AfterState})
	default:
		return port.RecordAdminActionResponse{}, invalid("/outcome", "исход однофазной записи — SUCCEEDED или FAILED")
	}
	if err != nil {
		return port.RecordAdminActionResponse{}, kind(err)
	}
	return port.RecordAdminActionResponse{AuditID: id}, nil
}

// BeginAdminAction — port.PlatformAdmin.
func (s *Service) BeginAdminAction(ctx context.Context, req port.BeginAdminActionRequest) (port.BeginAdminActionResponse, error) {
	in, err := intent(req.TenantID, req.Action, req.TargetType, req.TargetID, req.ReasonCode, req.BeforeState, req.ReasonDetail)
	if err != nil {
		return port.BeginAdminActionResponse{}, err
	}
	actor, err := operator(req.Actor)
	if err != nil {
		return port.BeginAdminActionResponse{}, err
	}
	corr, err := s.writer.Begin(ctx, actor, in)
	if err != nil {
		return port.BeginAdminActionResponse{}, kind(err)
	}
	return port.BeginAdminActionResponse{CorrelationID: corr}, nil
}

// CompleteAdminAction — port.PlatformAdmin.
func (s *Service) CompleteAdminAction(ctx context.Context, req port.CompleteAdminActionRequest) (port.CompleteAdminActionResponse, error) {
	if req.CorrelationID == uuid.Nil {
		return port.CompleteAdminActionResponse{}, invalid("/correlation_id", "нет идентификатора операции")
	}
	if req.Outcome != port.OutcomeSucceeded && req.Outcome != port.OutcomeFailed {
		return port.CompleteAdminActionResponse{}, invalid("/outcome", "исход завершения — SUCCEEDED или FAILED")
	}
	id, err := s.writer.Complete(ctx, req.CorrelationID, audit.Result{
		Outcome: audit.Outcome(req.Outcome), AfterState: req.AfterState, FailureReason: req.FailureReason,
	})
	if err != nil {
		return port.CompleteAdminActionResponse{}, kind(err)
	}
	return port.CompleteAdminActionResponse{AuditID: id}, nil
}

// QueryAdminLog — port.PlatformAdmin.
func (s *Service) QueryAdminLog(ctx context.Context, req port.QueryAdminLogRequest) (port.QueryAdminLogResponse, error) {
	f := audit.Filter{TenantID: req.TenantID, ActorID: strings.TrimSpace(req.ActorID),
		From: req.Range.From, To: req.Range.To, Limit: int(req.Page.Limit)}
	for _, a := range req.Actions {
		f.Actions = append(f.Actions, string(a))
	}
	views, next, err := s.query.Query(ctx, f, req.Page.Cursor)
	if err != nil {
		return port.QueryAdminLogResponse{}, kind(err)
	}
	out := port.QueryAdminLogResponse{Entries: make([]port.AdminLogEntry, 0, len(views)), Page: port.PageResponse{NextCursor: next}}
	for _, v := range views {
		out.Entries = append(out.Entries, port.AdminLogEntry{
			AuditID: v.AuditID, TenantID: v.TenantID, TenantName: v.TenantName,
			Actor:  port.Actor{Type: port.ActorType(v.Actor.Type), ID: v.Actor.ID},
			Action: port.AdminAction(v.Action), TargetType: v.TargetType, TargetID: v.TargetID,
			ReasonCode: port.ReasonCode(v.ReasonCode), Phase: port.ActionPhase(v.Phase), CorrelationID: v.CorrelationID,
			Outcome: port.ActionOutcome(v.Outcome), OccurredAt: v.OccurredAt,
		})
	}
	return out, nil
}

// intent проверяет действие и код основания по закрытым перечням.
func intent(tenant uuid.UUID, action port.AdminAction, targetType, targetID string, reason port.ReasonCode,
	before []byte, detail string) (audit.Intent, error) {
	if _, err := domain.ParseAction(string(action)); err != nil {
		return audit.Intent{}, invalid("/action", err.Error())
	}
	if _, err := domain.ParseReason(string(reason)); err != nil {
		return audit.Intent{}, invalid("/reason_code", err.Error())
	}
	return audit.Intent{TenantID: tenant, Action: string(action), TargetType: targetType, TargetID: targetID,
		ReasonCode: string(reason), BeforeState: before, ReasonDetail: strings.TrimSpace(detail)}, nil
}

// operator — субъект журнала операторов: только сотрудник платформы.
// Подстановка автоматического процесса или пользователя организации в
// журнал операторов была бы фальсификацией журнала (10j/10).
func operator(a port.Actor) (audit.Actor, error) {
	if a.Type != port.ActorPlatformOperator || strings.TrimSpace(a.ID) == "" {
		return audit.Actor{}, invalid("/actor", "в журнал операторов пишет только сотрудник платформы")
	}
	return audit.Actor{Type: audit.ActorPlatformOperator, ID: a.ID}, nil
}

func invalid(pointer, detail string) error {
	return apperr.InvalidInput(apperr.Violation{Pointer: pointer, Detail: detail, Code: "invalid"})
}

// kind — вид apperr ошибок журнала: нарушение правил записи — Invalid,
// нет начала операции — NotFound, чужой курсор — BadRequest; прочее —
// как есть (отказ хранилища — Internal/Unavailable от адаптера).
func kind(err error) error {
	switch {
	case errors.Is(err, audit.ErrInvalidEntry), errors.Is(err, audit.ErrPlatformPII):
		return apperr.Wrap(apperr.Invalid, err)
	case errors.Is(err, audit.ErrNoBegin):
		return apperr.Wrap(apperr.NotFound, err)
	case errors.Is(err, audit.ErrBadCursor):
		return apperr.Wrap(apperr.BadRequest, err)
	}
	return fmt.Errorf("admin: журнал операторов: %w", err)
}
