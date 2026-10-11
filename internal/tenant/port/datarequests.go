package port

import (
	"context"
	"time"

	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
	"alveola/internal/tenant/domain"
)

// DataRequests — заявки организации на выгрузку и удаление данных
// (tenant.proto, «Права субъекта данных», FR-46…FR-48; C4 L4 10e/11).
// Tenant Management владеет записью заявки, исполняет её Scheduler
// (10k/07) — по событию tenant.data-request.created ставит задание в свою
// очередь и сообщает состояние через UpdateDataRequestStatus. Набор методов
// входит в Tenant (встроен в интерфейс).
type DataRequests interface {
	// RequestDataExport создаёт заявку на выгрузку данных организации
	// (FR-46): состояние PENDING, срок — 30 дней (NFR-COMPL-1), событие
	// tenant.data-request.created — в той же транзакции. Исполняемая
	// заявка того же вида уже есть — ответ с ней (Created = false).
	// Право (Owner, organization.manage_billing) проверяет вызывающий.
	RequestDataExport(ctx context.Context, req RequestDataExportRequest) (RequestDataExportResponse, error)
	// GetDataRequest — заявка организации; чужая и несуществующая —
	// apperr.NotFound (FR-51).
	GetDataRequest(ctx context.Context, req GetDataRequestRequest) (GetDataRequestResponse, error)
	// ListDataRequests — заявки организации постранично, новые первыми
	// (FR-48). Пустой TenantID — служебный перебор незавершённых заявок
	// ВСЕХ организаций для планировщика (строка И-6 реестра служебных
	// доступов): в ответе только идентификаторы, вид, состояние и сроки, в
	// порядке срока исполнения.
	ListDataRequests(ctx context.Context, req ListDataRequestsRequest) (ListDataRequestsResponse, error)
	// UpdateDataRequestStatus — переход заявки, о котором сообщает
	// исполнитель (Scheduler). Повтор того же состояния — ответ без
	// изменений; недопустимый переход — apperr.Conflict; заявки нет —
	// apperr.NotFound.
	UpdateDataRequestStatus(ctx context.Context, req UpdateDataRequestStatusRequest) (UpdateDataRequestStatusResponse, error)
}

// Перечисления заявок.
type (
	DataRequestKind   = domain.DataRequestKind
	DataRequestStatus = domain.DataRequestStatus
)

// Значения перечислений заявок.
const (
	DataRequestExport   = domain.DataRequestExport
	DataRequestDeletion = domain.DataRequestDeletion

	DataRequestPending    = domain.DataRequestPending
	DataRequestInProgress = domain.DataRequestInProgress
	DataRequestReady      = domain.DataRequestReady
	DataRequestCompleted  = domain.DataRequestCompleted
	DataRequestFailed     = domain.DataRequestFailed
)

// DataRequestInfo — сообщение alveola.tenant.v1.DataRequest. Заявитель —
// RequestedByUserID (в .proto — Actor requested_by: заявку организации
// подаёт пользователь, другого вида субъекта здесь нет); ExportExpiresAt —
// поле 12, добавленное задачей R1.5.2: срок хранения архива клиенту нужен,
// а ссылку с ограниченным сроком Gateway выдаёт при чтении.
type DataRequestInfo struct {
	RequestID uuid.UUID
	TenantID  uuid.UUID
	Kind      DataRequestKind
	Status    DataRequestStatus
	// ExportURI — адрес архива в объектном хранилище (s3://бакет/ключ);
	// пусто — архива нет.
	ExportURI string
	// ExportExpiresAt — срок хранения архива; нулевое — архива нет.
	ExportExpiresAt time.Time
	RequestedAt     time.Time
	DueAt           time.Time
	// CompletedAt — нулевое — не завершена.
	CompletedAt time.Time
	// RequestedByUserID — uuid.Nil — обезличен.
	RequestedByUserID uuid.UUID
	FailureReason     string
}

// RequestDataExportRequest — alveola.tenant.v1.RequestDataExportRequest.
type RequestDataExportRequest struct {
	TenantID          uuid.UUID
	RequestedByUserID uuid.UUID
}

// RequestDataExportResponse — alveola.tenant.v1.RequestDataExportResponse.
// Created — расширение относительно .proto: false — возвращена уже
// исполняемая заявка.
type RequestDataExportResponse struct {
	Request DataRequestInfo
	Created bool
}

// GetDataRequestRequest — alveola.tenant.v1.GetDataRequestRequest.
type GetDataRequestRequest struct {
	RequestID uuid.UUID
	TenantID  uuid.UUID
}

// GetDataRequestResponse — alveola.tenant.v1.GetDataRequestResponse.
type GetDataRequestResponse struct {
	Request DataRequestInfo
}

// ListDataRequestsRequest — alveola.tenant.v1.ListDataRequestsRequest.
type ListDataRequestsRequest struct {
	// TenantID — uuid.Nil — служебный перебор всех организаций (И-6).
	TenantID uuid.UUID
	// Statuses — пусто — все (у служебного перебора — незавершённые).
	Statuses []DataRequestStatus
	Page     PageRequest
}

// ListDataRequestsResponse — alveola.tenant.v1.ListDataRequestsResponse.
type ListDataRequestsResponse struct {
	Requests []DataRequestInfo
	Page     PageResponse
}

// UpdateDataRequestStatusRequest — alveola.tenant.v1.UpdateDataRequestStatusRequest.
// ExportExpiresAt — поле 7, добавленное задачей R1.5.2 (срок архива при
// переходе в READY). Actor не перенесён: изменять состояние может только
// исполнитель, другого вызывающего у метода нет.
type UpdateDataRequestStatusRequest struct {
	TenantID        uuid.UUID
	RequestID       uuid.UUID
	Status          DataRequestStatus
	ExportURI       string
	ExportExpiresAt time.Time
	FailureReason   string
}

// UpdateDataRequestStatusResponse — alveola.tenant.v1.UpdateDataRequestStatusResponse.
type UpdateDataRequestStatusResponse struct {
	Request DataRequestInfo
}

// Топик и тип события создания заявки на выгрузку или удаление данных
// (R1.5.2). В 06-data-contracts.md, раздел 3, такого топика нет: C4 L3
// 10k-scheduler рисует постановку задания Tenant Management'ом прямо в
// очередь планировщика, а запись в чужую очередь запрещена
// (tenant-isolation.md, раздел 5.1, «Запись заданий в схему scheduler
// сторонними сервисами — исключена»). Событие пишется в tenants.outbox в
// транзакции заявки, ключ — tenant_id; потребитель — Scheduler
// (scheduler.data-requests). Расхождение передано в сверку документации.
const (
	TopicDataRequestCreated     = "tenant.data-request.created.v1"
	EventTypeDataRequestCreated = "alveola.tenant.v1.DataRequestCreated"
)

// DataRequestCreated — тело события tenant.data-request.created.
type DataRequestCreated struct {
	RequestID   uuid.UUID       `json:"request_id"`
	TenantID    uuid.UUID       `json:"tenant_id"`
	Kind        DataRequestKind `json:"kind"`
	RequestedAt msgbus.Millis   `json:"requested_at"`
	DueAt       msgbus.Millis   `json:"due_at"`
}
