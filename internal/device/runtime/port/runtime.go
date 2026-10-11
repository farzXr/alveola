package port

import (
	"context"
	"time"

	"github.com/google/uuid"

	"alveola/internal/device/runtime/domain"
)

// DeviceRuntime — входящий порт модуля: alveola.deviceruntime.v1.
// DeviceRuntimeService (00-conventions.md, раздел 2.2). На R0–R1 его
// реализует internal/device/runtime/app.Service внутри процесса (состояние
// связи — app/status, команды — app/commands, R1.2.3), на R2 —
// gRPC-клиент.
type DeviceRuntime interface {
	// GetDeviceStatus — состояние связи устройства организации. Ответ
	// отфильтрован по организации (10h/09, tenantFilterRule): устройство
	// другой организации и устройство без записи — UNKNOWN, не OFFLINE.
	GetDeviceStatus(ctx context.Context, req GetDeviceStatusRequest) (GetDeviceStatusResponse, error)
	// BatchGetDeviceStatus — состояние нескольких устройств одним вызовом
	// (дашборд, 10h/09 batchRule).
	BatchGetDeviceStatus(ctx context.Context, req BatchGetDeviceStatusRequest) (BatchGetDeviceStatusResponse, error)
	// EnqueueCommand — постановка команды устройству организации (FR-19;
	// 10h/07). Ответ — команда в состоянии ACCEPTED (или уже переданная,
	// если устройство на связи): «принята», а не «применена». Отказы:
	// устройство не в организации — NotFound; вид без исполнителя,
	// интервал вне 10–3600 с — Invalid; ключ идемпотентности с другой
	// командой — Conflict.
	EnqueueCommand(ctx context.Context, req EnqueueCommandRequest) (EnqueueCommandResponse, error)
	// GetCommand — команда организации; чужая и несуществующая —
	// NotFound.
	GetCommand(ctx context.Context, req GetCommandRequest) (GetCommandResponse, error)
	// ListCommands — команды устройства, новые первыми.
	ListCommands(ctx context.Context, req ListCommandsRequest) (ListCommandsResponse, error)
	// PurgeTenantData — удаление команд устройствам организации (FR-47;
	// R1.5.3). Идемпотентно. Вызывает планировщик (шаг саги).
	PurgeTenantData(ctx context.Context, req PurgeTenantDataRequest) (PurgeTenantDataResponse, error)
}

// CommandKind — вид команды (CommandKind .proto без префикса).
type CommandKind = domain.CommandKind

// Виды команд.
const (
	CommandSetTelemetryInterval = domain.CommandSetTelemetryInterval
	CommandRequestDiagnostics   = domain.CommandRequestDiagnostics
	CommandReboot               = domain.CommandReboot
)

// CommandState — состояние команды (CommandState .proto без префикса).
type CommandState = domain.CommandState

// Состояния команды.
const (
	CommandAccepted  = domain.CommandAccepted
	CommandPublished = domain.CommandPublished
	CommandApplied   = domain.CommandApplied
	CommandFailed    = domain.CommandFailed
	CommandExpired   = domain.CommandExpired
)

// Actor — кто поставил команду (alveola.common.v1.Actor).
type Actor = domain.Actor

// Command — сообщение Command .proto.
type Command = domain.Command

// EnqueueCommandRequest — alveola.deviceruntime.v1.EnqueueCommandRequest.
type EnqueueCommandRequest struct {
	TenantID uuid.UUID
	DeviceID uuid.UUID
	Kind     CommandKind
	// TelemetryIntervalSec — для SET_TELEMETRY_INTERVAL, 10–3600.
	TelemetryIntervalSec int32
	RequestedBy          Actor
	// IdempotencyKey — повтор с тем же ключом возвращает ту же команду, а
	// не ставит вторую (10h/07): страховка к ключу Gateway, если
	// хранилище ключей Redis утрачено.
	IdempotencyKey string
}

// EnqueueCommandResponse — alveola.deviceruntime.v1.EnqueueCommandResponse.
type EnqueueCommandResponse struct {
	Command Command
}

// GetCommandRequest — alveola.deviceruntime.v1.GetCommandRequest.
type GetCommandRequest struct {
	TenantID  uuid.UUID
	CommandID uuid.UUID
}

// GetCommandResponse — alveola.deviceruntime.v1.GetCommandResponse.
type GetCommandResponse struct {
	Command Command
}

// PageRequest — alveola.common.v1.PageRequest: Cursor — непрозрачная
// строка предыдущего ответа, Limit — 1–200 (0 — 50).
type PageRequest struct {
	Cursor string
	Limit  int32
}

// PageResponse — alveola.common.v1.PageResponse; пустой NextCursor —
// конец перечня.
type PageResponse struct {
	NextCursor string
}

// ListCommandsRequest — alveola.deviceruntime.v1.ListCommandsRequest
// (фильтр states добавит задача, которая начнёт его использовать).
type ListCommandsRequest struct {
	TenantID uuid.UUID
	DeviceID uuid.UUID
	Page     PageRequest
}

// ListCommandsResponse — alveola.deviceruntime.v1.ListCommandsResponse.
type ListCommandsResponse struct {
	Commands []Command
	Page     PageResponse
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
	// ReasonCertificateRevoked — сертификат отозван без отвязки (R1.6.2).
	ReasonCertificateRevoked = domain.ReasonCertificateRevoked
	// ReasonCleanDisconnect, ReasonNotReturnedAfterMaintenance — присутствие
	// в брокере (R1.2.5).
	ReasonCleanDisconnect             = domain.ReasonCleanDisconnect
	ReasonNotReturnedAfterMaintenance = domain.ReasonNotReturnedAfterMaintenance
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

// PurgeTenantDataRequest — alveola.deviceruntime.v1.PurgeTenantDataRequest.
type PurgeTenantDataRequest struct {
	TenantID      uuid.UUID
	DataRequestID uuid.UUID
}

// PurgeTenantDataResponse — alveola.deviceruntime.v1.PurgeTenantDataResponse.
type PurgeTenantDataResponse struct {
	DeletedCommands int64
}
