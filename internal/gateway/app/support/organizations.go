package support

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	adminport "alveola/internal/admin/port"
	tenantport "alveola/internal/tenant/port"
)

// statusState — состояние организации в записи журнала до и после
// операции (шифруется ключом организации).
type statusState struct {
	Status       tenantport.Status `json:"status"`
	StatusReason string            `json:"statusReason,omitempty"`
}

// BlockOrganization — административная блокировка организации за
// нарушение условий использования (FR-33, US-703; 10j/04 Tenant Operations
// Proxy). Порядок — журнал до действия (auditFirstRule): запись начала с
// состоянием до и введённым основанием (шифротекстом) → BlockTenant
// модуля организаций (статус, событие tenant.status.changed) → запись
// завершения с исходом. Код основания — TERMS_VIOLATION. Кэш состояния
// организации этой реплики сбрасывается сразу; на других репликах
// блокировка вступает в силу не позже срока кэша (tenantctx.DefaultTTL,
// 5 минут; 10a/05).
func (c *Console) BlockOrganization(ctx context.Context, op Operator, orgID uuid.UUID, reason string) (OrganizationSummary, error) {
	return c.changeStatus(ctx, op, orgID, reason, adminport.ActionTenantBlocked, adminport.ReasonTermsViolation,
		func() (tenantport.TenantInfo, error) {
			resp, err := c.tenants.BlockTenant(ctx, tenantport.BlockTenantRequest{TenantID: orgID, Reason: reason, SupportOperatorID: op.ID()})
			return resp.Tenant, err
		})
}

// UnblockOrganization снимает административную блокировку решением
// сотрудника (FR-33a): организация возвращается в статус до блокировки;
// не заблокированная администратором — 409 (запись завершения с исходом
// FAILED). Код основания — VIOLATION_RESOLVED.
func (c *Console) UnblockOrganization(ctx context.Context, op Operator, orgID uuid.UUID, reason string) (OrganizationSummary, error) {
	return c.changeStatus(ctx, op, orgID, reason, adminport.ActionTenantUnblocked, adminport.ReasonViolationResolved,
		func() (tenantport.TenantInfo, error) {
			resp, err := c.tenants.UnblockTenant(ctx, tenantport.UnblockTenantRequest{TenantID: orgID, Reason: reason, SupportOperatorID: op.ID()})
			return resp.Tenant, err
		})
}

// changeStatus — общая часть блокировки и снятия: организация (нет —
// 404 без записи: снимка названия несуществующей организации не
// сделать), начало операции в журнале, вызов модуля, завершение с
// исходом, сброс кэша состояния и сводка организации.
func (c *Console) changeStatus(ctx context.Context, op Operator, orgID uuid.UUID, reason string, action adminport.AdminAction,
	code adminport.ReasonCode, call func() (tenantport.TenantInfo, error)) (OrganizationSummary, error) {
	cur, err := c.tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: orgID})
	if err != nil {
		return OrganizationSummary{}, err
	}
	before, err := json.Marshal(statusState{Status: cur.Tenant.Status, StatusReason: cur.Tenant.StatusReason})
	if err != nil {
		return OrganizationSummary{}, fmt.Errorf("support: состояние организации: %w", err)
	}
	begin, err := c.audit.BeginAdminAction(ctx, adminport.BeginAdminActionRequest{
		TenantID: orgID, Actor: op.actor(), Action: action, TargetType: TargetOrganization, TargetID: orgID.String(),
		ReasonCode: code, BeforeState: before, ReasonDetail: reason,
	})
	if err != nil {
		return OrganizationSummary{}, err
	}
	info, opErr := call()
	if opErr == nil && c.cache != nil {
		// Сразу после смены статуса — и при отказе записи завершения ниже:
		// статус уже изменён.
		c.cache.Invalidate(orgID)
	}
	complete := adminport.CompleteAdminActionRequest{CorrelationID: begin.CorrelationID, Outcome: adminport.OutcomeSucceeded}
	if opErr != nil {
		complete.Outcome, complete.FailureReason = adminport.OutcomeFailed, opErr.Error()
	} else if complete.AfterState, err = json.Marshal(statusState{Status: info.Status, StatusReason: info.StatusReason}); err != nil {
		return OrganizationSummary{}, fmt.Errorf("support: состояние организации: %w", err)
	}
	if _, err := c.audit.CompleteAdminAction(ctx, complete); err != nil {
		return OrganizationSummary{}, err
	}
	if opErr != nil {
		return OrganizationSummary{}, opErr
	}
	return c.summary(ctx, info)
}
