package port

import (
	"context"
	"time"

	"github.com/google/uuid"

	"alveola/internal/device/runtime/domain"
)

// DeviceRuntime — входящий порт модуля: alveola.deviceruntime.v1.
// DeviceRuntimeService (00-conventions.md, раздел 2.2). На R0–R1 его
// реализует internal/device/runtime/app/status.Service внутри процесса,
// на R2 — gRPC-клиент. Команды (EnqueueCommand и прочие) добавит задача,
// которая их реализует (R1.2.3).
type DeviceRuntime interface {
	// GetDeviceStatus — состояние связи устройства организации. Ответ
	// отфильтрован по организации (10h/09, tenantFilterRule): устройство
	// другой организации и устройство без записи — UNKNOWN, не OFFLINE.
	GetDeviceStatus(ctx context.Context, req GetDeviceStatusRequest) (GetDeviceStatusResponse, error)
	// BatchGetDeviceStatus — состояние нескольких устройств одним вызовом
	// (дашборд, 10h/09 batchRule).
	BatchGetDeviceStatus(ctx context.Context, req BatchGetDeviceStatusRequest) (BatchGetDeviceStatusResponse, error)
}

// ConnectivityState — состояние связи; значения — ConnectivityState
// device_runtime.proto без префикса.
type ConnectivityState = domain.Status

// Состояния связи.
const (
	StateUnknown = domain.StatusUnknown
	StateOnline  = domain.StatusOnline
	StateOffline = domain.StatusOffline
)

// StatusReason — причина последней смены состояния.
type StatusReason = domain.Reason

// Причины смены состояния.
const (
	ReasonUnknown          = domain.ReasonUnknown
	ReasonHeartbeatTimeout = domain.ReasonHeartbeatTimeout
	ReasonReconnect        = domain.ReasonReconnect
	ReasonDeviceUnbound    = domain.ReasonDeviceUnbound
)

// DeviceConnectivity — сообщение DeviceConnectivity. Нулевое время —
// «не было».
type DeviceConnectivity struct {
	DeviceID   uuid.UUID
	TenantID   uuid.UUID
	SiteID     uuid.UUID
	State      ConnectivityState
	Reason     StatusReason
	LastSeenAt time.Time
	ChangedAt  time.Time
	// TimeoutSec — порог ожидания признака живости устройства.
	TimeoutSec int32
}

// GetDeviceStatusRequest — alveola.deviceruntime.v1.GetDeviceStatusRequest.
type GetDeviceStatusRequest struct {
	TenantID uuid.UUID
	DeviceID uuid.UUID
}

// GetDeviceStatusResponse — alveola.deviceruntime.v1.GetDeviceStatusResponse.
type GetDeviceStatusResponse struct {
	Connectivity DeviceConnectivity
}

// BatchGetDeviceStatusRequest —
// alveola.deviceruntime.v1.BatchGetDeviceStatusRequest. Перечень
// устройств уже отфильтрован вызывающим по области действия (10h/09);
// поле site_filter добавит задача, которая начнёт его обрабатывать.
type BatchGetDeviceStatusRequest struct {
	TenantID  uuid.UUID
	DeviceIDs []uuid.UUID
}

// BatchGetDeviceStatusResponse —
// alveola.deviceruntime.v1.BatchGetDeviceStatusResponse: по элементу на
// каждое запрошенное устройство, в порядке запроса.
type BatchGetDeviceStatusResponse struct {
	Items []DeviceConnectivity
}
