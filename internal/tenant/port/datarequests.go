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
	// RequestDataDeletion создаёт заявку на удаление данных организации
	// (FR-47; R1.5.3): фраза подтверждения обязана совпасть с названием
	// организации (иначе apperr.Invalid /confirmationPhrase); в той же
	// транзакции организация переходит в PENDING_DELETION
	// (tenant.status.changed) — приём показаний и изменения прекращаются,
	// пока сага удаляет данные. Исполняемая заявка на удаление уже есть —
	// ответ с ней. Заблокированная администратором организация удаление не
	// запрашивает (FR-33) — apperr.TenantBlocked. Право (Owner) и второй
	// фактор (FR-2a) проверяет вызывающий.
	RequestDataDeletion(ctx context.Context, req RequestDataDeletionRequest) (RequestDataDeletionResponse, error)
	// PurgeTenantData — удаление части данных организации шагом саги
	// (FR-47; R1.5.3): площадки с ролями на них либо участники,
	// приглашения и строка организации; заявки остаются (FR-48), заявитель
	// обезличивается. Идемпотентно. Вызывает планировщик.
	PurgeTenantData(ctx context.Context, req PurgeTenantDataRequest) (PurgeTenantDataResponse, error)
	// ReplayDeletion — заявка на удаление после восстановления резервной
	// копии (FR-47a; R1.5.4), по записи журнала уничтожений ключей: копия
	// могла вернуть строки организации. Заявки RequestID в копии нет —
	// она создаётся с тем же идентификатором и сроком (PENDING, событие
	// tenant.data-request.created); есть и не исполнена — шаги
	// начинаются заново (FAILED → IN_PROGRESS); исполнена — новая заявка.
	// Строка организации в копии есть — снова PENDING_DELETION. Заявитель
	// обезличен. Вызывает alveola data replay-deletions.
	ReplayDeletion(ctx context.Context, req ReplayDeletionRequest) (ReplayDeletionResponse, error)
	// RequestSubjectExport — заявка субъекта персональных данных на
	// выгрузку его данных (FR-48a; R1.5.5): PENDING, срок —
	// domain.SubjectExportTerm, событие tenant.data-request.created в той
	// же транзакции. Исполняемая заявка того же субъекта — ответ с ней.
	// Заявка видна только субъекту (GetDataRequest с SubjectUserID), в
	// перечне заявок организации её нет.
	RequestSubjectExport(ctx context.Context, req RequestSubjectRequest) (RequestSubjectResponse, error)
	// RequestSubjectDeletion — заявка субъекта на уничтожение его данных
	// (FR-48a; R1.5.5): в той же транзакции субъект покидает организацию
	// (tenant.member.changed REMOVED: учётная запись отключается, профиль
	// обезличивается, каналы отзываются, сессии завершаются, роли на
	// площадках удаляются); единственный владелец — apperr.Conflict с
	// пояснением (FR-50). Срок — domain.SubjectDeletionTerm.
	RequestSubjectDeletion(ctx context.Context, req RequestSubjectRequest) (RequestSubjectResponse, error)
}

// Перечисления заявок.
type (
	DataRequestKind   = domain.DataRequestKind
	DataRequestStatus = domain.DataRequestStatus
	// DeletionStepStatus, DeletionStep — шаги саги удаления (R1.5.3).
	DeletionStepStatus = domain.DeletionStepStatus
	DeletionStep       = domain.DeletionStep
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

	DeletionStepPending = domain.DeletionStepPending
	DeletionStepDone    = domain.DeletionStepDone
	DeletionStepFailed  = domain.DeletionStepFailed
	DeletionStepSkipped = domain.DeletionStepSkipped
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
	// Steps — шаги саги удаления (R1.5.3).
	Steps []DeletionStep
	// SubjectUserID — субъект, чья заявка (R1.5.5); uuid.Nil — заявка
	// организации.
	SubjectUserID uuid.UUID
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
	// Steps — шаги саги удаления (поле 8, R1.5.3): заменяют сохранённые;
	// nil — не меняются.
	Steps []DeletionStep
}

// UpdateDataRequestStatusResponse — alveola.tenant.v1.UpdateDataRequestStatusResponse.
type UpdateDataRequestStatusResponse struct {
	Request DataRequestInfo
}

// RequestDataDeletionRequest — alveola.tenant.v1.RequestDataDeletionRequest.
type RequestDataDeletionRequest struct {
	TenantID           uuid.UUID
	RequestedByUserID  uuid.UUID
	ConfirmationPhrase string
}

// RequestDataDeletionResponse — alveola.tenant.v1.RequestDataDeletionResponse;
// Created — как у выгрузки.
type RequestDataDeletionResponse struct {
	Request DataRequestInfo
	Created bool
}

// PurgePart — часть данных организации, удаляемая шагом саги
// (alveola.tenant.v1.PurgePart без префикса).
type PurgePart string

// Части данных организации.
const (
	// PurgeSites — площадки и роли участников на них.
	PurgeSites PurgePart = "SITES"
	// PurgeOrganization — участники, приглашения и строка организации.
	PurgeOrganization PurgePart = "ORGANIZATION"
)

// PurgeTenantDataRequest — alveola.tenant.v1.PurgeTenantDataRequest.
type PurgeTenantDataRequest struct {
	TenantID      uuid.UUID
	DataRequestID uuid.UUID
	Part          PurgePart
}

// PurgeTenantDataResponse — alveola.tenant.v1.PurgeTenantDataResponse.
type PurgeTenantDataResponse struct {
	DeletedRows int64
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

// ReplayDeletionRequest — заявка на удаление из журнала уничтожений.
type ReplayDeletionRequest struct {
	TenantID  uuid.UUID
	RequestID uuid.UUID
	// RequestedAt — подача исходной заявки: срок исполнения повторной
	// отсчитывается от неё (NFR-COMPL-1).
	RequestedAt time.Time
}

// ReplayDeletionResponse — заявка, которую исполнит сага; Created —
// создана заново.
type ReplayDeletionResponse struct {
	Request DataRequestInfo
	Created bool
}

// RequestSubjectRequest — alveola.tenant.v1.RequestSubjectExportRequest и
// RequestSubjectDeletionRequest (R1.5.5).
type RequestSubjectRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
}

// RequestSubjectResponse — заявка субъекта; Created — создана этим
// вызовом.
type RequestSubjectResponse struct {
	Request DataRequestInfo
	Created bool
}
