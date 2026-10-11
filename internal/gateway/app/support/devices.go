package support

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	adminport "alveola/internal/admin/port"
	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
)

// DeviceView — диагностическое представление устройства для сотрудника
// поддержки (FR-34a, US-704; SupportDeviceView): состояние, организация,
// сертификат, блокировка попыток привязки, отказы обработки и последний
// признак живости. Кода привязки и помещения в типе нет (T-77, 10j/03).
type DeviceView struct {
	deviceport.FindDeviceBySerialResponse
	// LastSeenAt — последний признак живости (Device Runtime); нулевое —
	// не привязано либо сведений нет.
	LastSeenAt time.Time
}

// FindDevice — поиск устройства по серийному номеру с корпуса (FR-34a,
// US-704): реестр устройств (поперёк организаций, строка И-2) и последний
// признак живости привязанного устройства. Показ — чтение клиентских
// данных: запись CLIENT_DATA_VIEWED с объектом device до выдачи (у
// привязанного — в организации устройства, у непривязанного — уровня
// платформы). Ненайденный номер — 404 без записи: данных не показано.
// Сведения о связи не обязательны: их отказ — без lastSeenAt, а не отказ
// поиска.
func (c *Console) FindDevice(ctx context.Context, op Operator, serial string) (DeviceView, error) {
	r, err := c.devices.FindDeviceBySerial(ctx, deviceport.FindDeviceBySerialRequest{SerialNumber: serial, SupportOperator: op.ID()})
	if err != nil {
		return DeviceView{}, err
	}
	v := DeviceView{FindDeviceBySerialResponse: r}
	d := r.Device
	if d.TenantID != uuid.Nil && c.runtime != nil {
		st, err := c.runtime.GetDeviceStatus(ctx, runtimeport.GetDeviceStatusRequest{TenantID: d.TenantID, DeviceID: d.DeviceID})
		if err != nil {
			c.logger.WarnContext(ctx, "support: состояние связи устройства недоступно", "device_id", d.DeviceID, "err", err)
		} else {
			v.LastSeenAt = st.Connectivity.LastSeenAt
		}
	}
	if _, err := c.audit.RecordAdminAction(ctx, adminport.RecordAdminActionRequest{
		TenantID: d.TenantID, Actor: op.actor(), Action: adminport.ActionClientDataViewed, TargetType: TargetDevice,
		TargetID: d.DeviceID.String(), ReasonCode: adminport.ReasonSupportRequest, Outcome: adminport.OutcomeSucceeded,
	}); err != nil {
		return DeviceView{}, err
	}
	return v, nil
}

// ResetClaimCode — снятие блокировки попыток привязки и перевыпуск кода
// непривязанного устройства (FR-14a, FR-14b; 10j/05 Device Operations
// Proxy): журнал до действия (CLAIM_CODE_RESET, SUPPORT_REQUEST) →
// перевыпуск → завершение с исходом. С orgID — организация обратившегося:
// снимается и её блокировка попыток, запись журнала — в её организации с
// основанием шифротекстом её ключа; без orgID — запись уровня платформы,
// и введённое основание в журнал не попадает (шифровать нечем). Новый код
// возвращается один раз и не записывается никуда — ни в журнал, ни в
// журнал процесса (10j/05, secretHandling).
func (c *Console) ResetClaimCode(ctx context.Context, op Operator, deviceID, orgID uuid.UUID, reason string) (string, error) {
	begin := adminport.BeginAdminActionRequest{
		TenantID: orgID, Actor: op.actor(), Action: adminport.ActionClaimCodeReset, TargetType: TargetDevice,
		TargetID: deviceID.String(), ReasonCode: adminport.ReasonSupportRequest,
	}
	if orgID != uuid.Nil {
		begin.ReasonDetail = reason
	}
	started, err := c.audit.BeginAdminAction(ctx, begin)
	if err != nil {
		return "", err
	}
	resp, opErr := c.devices.ResetClaimCode(ctx, deviceport.ResetClaimCodeRequest{DeviceID: deviceID, SupportOperator: op.ID(), TenantID: orgID})
	complete := adminport.CompleteAdminActionRequest{CorrelationID: started.CorrelationID, Outcome: adminport.OutcomeSucceeded}
	if opErr != nil {
		complete.Outcome = adminport.OutcomeFailed
		if orgID != uuid.Nil {
			complete.FailureReason = opErr.Error()
		}
	}
	if _, err := c.audit.CompleteAdminAction(ctx, complete); err != nil {
		return "", err
	}
	if opErr != nil {
		return "", opErr
	}
	return resp.NewClaimCode, nil
}

// rebindState — организация устройства в записи журнала до и после
// перепривязки (шифруется ключом прежней организации).
type rebindState struct {
	OrganizationID    uuid.UUID `json:"organizationId"`
	BindingGeneration int64     `json:"bindingGeneration,omitempty"`
}

// ForceRebind — принудительная перепривязка устройства из ожидаемой
// текущей организации from в организацию to (FR-34, US-702; 10j/05 Device
// Operations Proxy): журнал до действия (DEVICE_FORCE_REBOUND,
// OWNERSHIP_TRANSFER, в организации from — её устройство уходит; основание
// — шифротекстом её ключа) → перепривязка реестром устройств (сверка
// ожидаемой организации, отзыв сертификата событием FORCE_REBOUND, новый
// код) → завершение с исходом и организацией после. Новый код
// возвращается один раз и не записывается никуда.
func (c *Console) ForceRebind(ctx context.Context, op Operator, deviceID, from, to uuid.UUID, reason string) (deviceport.ForceRebindDeviceResponse, error) {
	before, err := json.Marshal(rebindState{OrganizationID: from})
	if err != nil {
		return deviceport.ForceRebindDeviceResponse{}, fmt.Errorf("support: состояние устройства: %w", err)
	}
	started, err := c.audit.BeginAdminAction(ctx, adminport.BeginAdminActionRequest{
		TenantID: from, Actor: op.actor(), Action: adminport.ActionDeviceForceRebound, TargetType: TargetDevice,
		TargetID: deviceID.String(), ReasonCode: adminport.ReasonOwnershipTransfer, BeforeState: before, ReasonDetail: reason,
	})
	if err != nil {
		return deviceport.ForceRebindDeviceResponse{}, err
	}
	resp, opErr := c.devices.ForceRebindDevice(ctx, deviceport.ForceRebindDeviceRequest{
		DeviceID: deviceID, FromTenantID: from, ToTenantID: to, SupportOperator: op.ID(),
	})
	complete := adminport.CompleteAdminActionRequest{CorrelationID: started.CorrelationID, Outcome: adminport.OutcomeSucceeded}
	if opErr != nil {
		complete.Outcome, complete.FailureReason = adminport.OutcomeFailed, opErr.Error()
	} else if complete.AfterState, err = json.Marshal(rebindState{OrganizationID: resp.Device.TenantID,
		BindingGeneration: resp.Device.BindingGeneration}); err != nil {
		return deviceport.ForceRebindDeviceResponse{}, fmt.Errorf("support: состояние устройства: %w", err)
	}
	if _, err := c.audit.CompleteAdminAction(ctx, complete); err != nil {
		return deviceport.ForceRebindDeviceResponse{}, err
	}
	if opErr != nil {
		return deviceport.ForceRebindDeviceResponse{}, opErr
	}
	return resp, nil
}
