package httpin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"alveola/api"
	adminport "alveola/internal/admin/port"
	"alveola/internal/gateway/app/support"
	"alveola/internal/platform/apperr"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// errNoConsole — сервер собран без консоли поддержки (Deps.Support):
// операции /support/** обслуживает только слушатель консоли.
var errNoConsole = errors.New("httpin: консоль поддержки на этом слушателе не обслуживается")

// console — консоль поддержки и оператор запроса. Без консоли — 404, как
// у нереализованной операции: клиентский слушатель маршрутов /support/**
// не регистрирует вовсе (IsSupport), это — вторая линия.
func (s *Server) console(ctx context.Context) (*support.Console, support.Operator, error) {
	if s.support == nil {
		return nil, support.Operator{}, apperr.Wrap(apperr.NotFound, errNoConsole)
	}
	op, err := support.OperatorFrom(ctx)
	if err != nil {
		return nil, support.Operator{}, err
	}
	return s.support, op, nil
}

// SupportListOrganizations — GET /support/organizations: перечень
// организаций платформы со статусом, тарифом и счётчиками (FR-32,
// US-701; x-required-permission platform:support — staff.Middleware).
// Только метаданные: показаний и персональных данных участников в ответе
// нет по построению (support.OrganizationSummary).
func (s *Server) SupportListOrganizations(ctx context.Context, req api.SupportListOrganizationsRequestObject) (api.SupportListOrganizationsResponseObject, error) {
	c, op, err := s.console(ctx)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	f := support.OrganizationFilter{Cursor: p.Cursor, Limit: p.Limit}
	if req.Params.Query != nil {
		f.Query = strings.TrimSpace(*req.Params.Query)
	}
	if req.Params.Status != nil {
		for _, st := range *req.Params.Status {
			ps, ok := parseTenantStatus(st)
			if !ok {
				return nil, apperr.Wrap(apperr.BadRequest, errBadStatus)
			}
			f.Statuses = append(f.Statuses, ps)
		}
	}
	items, next, err := c.ListOrganizations(ctx, op, f)
	if err != nil {
		return nil, err
	}
	out := api.SupportOrganizationList{Items: make([]api.SupportOrganization, 0, len(items)), NextCursor: nextCursor(next)}
	for _, o := range items {
		out.Items = append(out.Items, supportOrganization(o))
	}
	return api.SupportListOrganizations200JSONResponse(out), nil
}

// errBadStatus — статус организации не из перечня контракта.
var errBadStatus = errors.New("httpin: неизвестный статус организации")

// parseTenantStatus — статус контракта в перечне порта.
func parseTenantStatus(st api.TenantStatus) (tenantport.Status, bool) {
	for ps, v := range tenantStatus {
		if v == st {
			return ps, true
		}
	}
	return "", false
}

// supportOrganization — сводка организации консоли в типе контракта.
func supportOrganization(o support.OrganizationSummary) api.SupportOrganization {
	devices, users := int(o.DeviceCount), int(o.UserCount)
	overridden, created := o.LimitsOverridden, o.CreatedAt.UTC()
	return api.SupportOrganization{
		Id: o.ID.String(), Name: o.Name, Plan: api.SupportOrganizationPlan(strings.ToLower(string(o.Plan))),
		Status: tenantStatus[o.Status], DeviceCount: &devices, UserCount: &users,
		LimitsOverridden: &overridden, CreatedAt: &created,
	}
}

// SupportListAuditLog — GET /support/audit-log: журнал административных
// действий (FR-35, NFR-AUD-1; x-required-permission platform:support).
// Отбор — по организации, сотруднику и периоду; новые записи первыми.
// Само чтение журнала записывается в журнал (support.ListAuditLog).
func (s *Server) SupportListAuditLog(ctx context.Context, req api.SupportListAuditLogRequestObject) (api.SupportListAuditLogResponseObject, error) {
	c, op, err := s.console(ctx)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	f := support.AuditFilter{Cursor: p.Cursor, Limit: p.Limit}
	if req.Params.OrgId != nil && strings.TrimSpace(*req.Params.OrgId) != "" {
		id, err := uuid.Parse(strings.TrimSpace(*req.Params.OrgId))
		if err != nil {
			return nil, apperr.Wrap(apperr.BadRequest, errBadOrgFilter)
		}
		f.TenantID = id
	}
	if req.Params.OperatorId != nil {
		f.OperatorID = strings.TrimSpace(*req.Params.OperatorId)
	}
	if req.Params.From != nil {
		f.From = *req.Params.From
	}
	if req.Params.To != nil {
		f.To = *req.Params.To
	}
	entries, next, err := c.ListAuditLog(ctx, op, f)
	if err != nil {
		return nil, err
	}
	out := api.AuditLogPage{Items: make([]api.AuditLogEntry, 0, len(entries)), NextCursor: nextCursor(next)}
	for _, e := range entries {
		out.Items = append(out.Items, auditLogEntry(e))
	}
	return api.SupportListAuditLog200JSONResponse(out), nil
}

// errBadOrgFilter — отбор журнала по организации — не идентификатор.
var errBadOrgFilter = errors.New("httpin: orgId отбора журнала — не идентификатор организации")

// auditPhase, auditOutcome — фаза и исход записи журнала в перечнях
// контракта.
var (
	auditPhase = map[adminport.ActionPhase]api.AuditLogEntryPhase{
		adminport.PhaseSingle: api.AuditLogEntryPhaseSingle, adminport.PhaseBegin: api.AuditLogEntryPhaseBegin,
		adminport.PhaseComplete: api.AuditLogEntryPhaseComplete,
	}
	auditOutcome = map[adminport.ActionOutcome]api.AuditLogEntryOutcome{
		adminport.OutcomeSucceeded: api.AuditLogEntryOutcomeSucceeded, adminport.OutcomeFailed: api.AuditLogEntryOutcomeFailed,
	}
)

// auditLogEntry — запись журнала в типе контракта. Актор журнала
// операторов — всегда сотрудник платформы (actorType platformOperator):
// другие субъекты сюда не пишутся (admin.Service отвергает их запись).
func auditLogEntry(e adminport.AdminLogEntry) api.AuditLogEntry {
	actorID, reason, target := e.Actor.ID, string(e.ReasonCode), e.TargetID
	out := api.AuditLogEntry{
		Id: e.AuditID.String(), ActorType: api.AuditLogEntryActorTypePlatformOperator, ActorId: &actorID,
		Action: string(e.Action), TargetType: e.TargetType, TargetId: &target, ReasonCode: &reason,
		OccurredAt: e.OccurredAt.UTC(),
	}
	if e.TenantID != uuid.Nil {
		org := e.TenantID.String()
		out.OrgId = &org
	}
	if e.TenantName != "" {
		name := e.TenantName
		out.OrgName = &name
	}
	if ph, ok := auditPhase[e.Phase]; ok {
		out.Phase = &ph
	}
	if oc, ok := auditOutcome[e.Outcome]; ok {
		out.Outcome = &oc
	}
	if e.CorrelationID != uuid.Nil {
		corr := e.CorrelationID.String()
		out.CorrelationId = &corr
	}
	return out
}

// minReasonLength — минимальная длина основания операций консоли
// (minLength: 10 схемы SupportReason контракта): короткое основание
// неотличимо от ошибки оператора (10j/04, BlockInput).
const minReasonLength = 10

// reasonOf — основание операции консоли из тела: без тела — 400, короче
// minReasonLength символов либо с пробельным символом в начале или в
// конце — 422 /reason. Это ровно схема SupportReason контракта (minLength и
// pattern): пробельные края отвергаются, а не обрезаются. При обрезке
// длина на сервере считалась бы после неё, а по контракту — у строки
// целиком, и основание «9 символов и перевод строки», допустимое по
// контракту, сервер отвергал бы. Пробельный символ — unicode.IsSpace
// (strings.TrimSpace), свойство Unicode White_Space: тот же класс, что
// перечислен в pattern (сверку держит TestReasonOf_MatchesContract).
func reasonOf(present bool, reason string) (string, error) {
	if !present {
		return "", apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	if utf8.RuneCountInString(reason) < minReasonLength {
		return "", apperr.InvalidInput(apperr.Violation{
			Pointer: "/reason", Detail: "основание — не короче 10 символов", Code: "too-short",
		})
	}
	if strings.TrimSpace(reason) != reason {
		return "", apperr.InvalidInput(apperr.Violation{
			Pointer: "/reason", Detail: "основание не начинается и не заканчивается пробелом или переводом строки", Code: "invalid-format",
		})
	}
	return reason, nil
}

// SupportBlockOrganization — POST /support/organizations/{orgId}/block:
// административная блокировка за нарушение условий использования (FR-33,
// US-703; x-required-permission platform:support). Основание обязательно;
// действие — в журнале аудита до и после выполнения.
func (s *Server) SupportBlockOrganization(ctx context.Context, req api.SupportBlockOrganizationRequestObject) (api.SupportBlockOrganizationResponseObject, error) {
	c, op, err := s.console(ctx)
	if err != nil {
		return nil, err
	}
	org, err := parseID(req.OrgId)
	if err != nil {
		return nil, err
	}
	var body string
	if req.Body != nil {
		body = req.Body.Reason
	}
	reason, err := reasonOf(req.Body != nil, body)
	if err != nil {
		return nil, err
	}
	o, err := c.BlockOrganization(ctx, op, org, reason)
	if err != nil {
		return nil, err
	}
	return api.SupportBlockOrganization200JSONResponse(supportOrganization(o)), nil
}

// SupportSetLimitOverride — PUT /support/organizations/{orgId}/limit-override
// (FR-45). Запись расширения — задача R3.3.1, до неё операция отвечает 404,
// как нереализованная. Предел deviceLimit действует уже сейчас: организацию
// больше MaxLatestDevices устройств дашборд показал бы не целиком (R0.6.7).
func (s *Server) SupportSetLimitOverride(ctx context.Context, req api.SupportSetLimitOverrideRequestObject) (api.SupportSetLimitOverrideResponseObject, error) {
	if _, _, err := s.console(ctx); err != nil {
		return nil, err
	}
	if req.Body != nil && req.Body.DeviceLimit != nil && *req.Body.DeviceLimit > aggregationport.MaxLatestDevices {
		return nil, apperr.InvalidInput(apperr.Violation{
			Pointer: "/deviceLimit", Detail: fmt.Sprintf("не больше %d устройств", aggregationport.MaxLatestDevices), Code: "out-of-range",
		})
	}
	return nil, notImplemented("SupportSetLimitOverride")
}

// SupportUnblockOrganization — POST /support/organizations/{orgId}/unblock:
// снятие административной блокировки решением сотрудника (FR-33a).
// Организация не заблокирована администратором — 409 (приостановка за
// неоплату этим вызовом не снимается).
func (s *Server) SupportUnblockOrganization(ctx context.Context, req api.SupportUnblockOrganizationRequestObject) (api.SupportUnblockOrganizationResponseObject, error) {
	c, op, err := s.console(ctx)
	if err != nil {
		return nil, err
	}
	org, err := parseID(req.OrgId)
	if err != nil {
		return nil, err
	}
	var body string
	if req.Body != nil {
		body = req.Body.Reason
	}
	reason, err := reasonOf(req.Body != nil, body)
	if err != nil {
		return nil, err
	}
	o, err := c.UnblockOrganization(ctx, op, org, reason)
	if err != nil {
		return nil, err
	}
	return api.SupportUnblockOrganization200JSONResponse(supportOrganization(o)), nil
}
