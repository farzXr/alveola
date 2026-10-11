package domain

import (
	"errors"
	"fmt"
)

// AdminAction — административное действие сотрудника платформы;
// значения — alveola.admin.v1.AdminAction без префикса.
type AdminAction string

// Действия журнала операторов (FR-35).
const (
	ActionTenantBlocked      AdminAction = "TENANT_BLOCKED"
	ActionTenantUnblocked    AdminAction = "TENANT_UNBLOCKED"
	ActionLimitOverrideSet   AdminAction = "LIMIT_OVERRIDE_SET"
	ActionDeviceForceRebound AdminAction = "DEVICE_FORCE_REBOUND"
	ActionClaimCodeReset     AdminAction = "CLAIM_CODE_RESET"
	ActionCertificateRevoked AdminAction = "CERTIFICATE_REVOKED"
	// ActionClientDataViewed — чтение клиентских данных сотрудником
	// (фиксируется наравне с изменениями, T-71a).
	ActionClientDataViewed AdminAction = "CLIENT_DATA_VIEWED"
)

// AdminActions — все действия в порядке перечисления контракта.
var AdminActions = []AdminAction{
	ActionTenantBlocked, ActionTenantUnblocked, ActionLimitOverrideSet, ActionDeviceForceRebound,
	ActionClaimCodeReset, ActionCertificateRevoked, ActionClientDataViewed,
}

// ErrUnknownAction — действие не из перечня alveola.admin.v1.AdminAction.
var ErrUnknownAction = errors.New("admin: неизвестное административное действие")

// ParseAction проверяет, что действие — из перечня.
func ParseAction(s string) (AdminAction, error) {
	for _, a := range AdminActions {
		if string(a) == s {
			return a, nil
		}
	}
	return "", fmt.Errorf("%w: %q", ErrUnknownAction, s)
}

// ReasonCode — код основания записи журнала из закрытого перечня
// (06-data-contracts.md, раздел 4.1, решение 2): свободного текста в
// открытых колонках журнала нет — произвольная строка позволила бы внести
// в неизменяемую запись персональные данные, которые потом нельзя
// обезличить. Причина, введённая сотрудником, хранится только
// зашифрованной (уточнение в after_state_ciphertext).
type ReasonCode string

// Коды основания. Код назначает операция консоли, а не сотрудник: у
// каждой операции одно основание по существу, а введённый текст — его
// уточнение.
const (
	// ReasonSupportRequest — обращение клиента в поддержку: просмотр
	// данных организации и устройства, перевыпуск кода привязки.
	ReasonSupportRequest ReasonCode = "SUPPORT_REQUEST"
	// ReasonTermsViolation — нарушение условий использования (FR-33).
	ReasonTermsViolation ReasonCode = "TERMS_VIOLATION"
	// ReasonViolationResolved — нарушение устранено, блокировка снимается
	// решением сотрудника (FR-33a).
	ReasonViolationResolved ReasonCode = "VIOLATION_RESOLVED"
	// ReasonOwnershipTransfer — передача устройства другой организации,
	// в том числе при смене юрлица клиента (FR-34).
	ReasonOwnershipTransfer ReasonCode = "OWNERSHIP_TRANSFER"
	// ReasonMFARequired — отказ: второй фактор не подтверждён или
	// подтверждение старше 15 минут (FR-4, FR-2a).
	ReasonMFARequired ReasonCode = "MFA_REQUIRED"
	// ReasonPermissionDenied — отказ: у сотрудника нет роли
	// platform:support.
	ReasonPermissionDenied ReasonCode = "PERMISSION_DENIED"
)

// ReasonCodes — закрытый перечень кодов основания.
var ReasonCodes = []ReasonCode{
	ReasonSupportRequest, ReasonTermsViolation, ReasonViolationResolved, ReasonOwnershipTransfer,
	ReasonMFARequired, ReasonPermissionDenied,
}

// ErrUnknownReason — код основания не из закрытого перечня.
var ErrUnknownReason = errors.New("admin: код основания не из закрытого перечня")

// ParseReason проверяет код основания.
func ParseReason(s string) (ReasonCode, error) {
	for _, r := range ReasonCodes {
		if string(r) == s {
			return r, nil
		}
	}
	return "", fmt.Errorf("%w: %q", ErrUnknownReason, s)
}
