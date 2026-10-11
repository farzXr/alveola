package domain

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Ошибки заявок на выгрузку и удаление данных (00-conventions.md, раздел 8).
var (
	// ErrDataRequestNotFound — заявки нет в организации контекста либо она
	// чужая (FR-51).
	ErrDataRequestNotFound = errors.New("tenant: заявка на выгрузку или удаление данных не найдена")
	// ErrDataRequestTransition — переход состояния заявки недопустим
	// (10e/11, statusSemantics): готовность бывает только у выгрузки,
	// исполненная и прерванная заявки не меняются.
	ErrDataRequestTransition = errors.New("tenant: недопустимый переход состояния заявки")
)

// OrganizationRequestTerm — срок исполнения заявки организации: не позднее
// 30 дней с подачи (NFR-COMPL-1, договорный срок). Хранится в заявке
// (due_at), а не вычисляется при чтении: по нему наблюдатель сроков
// планировщика ищет заявки под угрозой (10e/11, DataRequest).
const OrganizationRequestTerm = 30 * 24 * time.Hour

// DataRequestKind — вид заявки; значения — alveola.tenant.v1.DataRequestKind
// без префикса.
type DataRequestKind string

// Виды заявок.
const (
	// DataRequestExport — выгрузка данных организации (FR-46).
	DataRequestExport DataRequestKind = "EXPORT"
	// DataRequestDeletion — удаление данных организации (FR-47).
	DataRequestDeletion DataRequestKind = "DELETION"
)

// DataRequestStatus — состояние заявки; значения —
// alveola.tenant.v1.DataRequestStatus без префикса (10e/11,
// statusSemantics).
type DataRequestStatus string

// Состояния заявки.
const (
	// DataRequestPending — заявка создана, задание планировщика в очереди.
	DataRequestPending DataRequestStatus = "PENDING"
	// DataRequestInProgress — исполнитель взял задание.
	DataRequestInProgress DataRequestStatus = "IN_PROGRESS"
	// DataRequestReady — только выгрузка: архив сформирован и доступен по
	// ссылке с ограниченным сроком.
	DataRequestReady DataRequestStatus = "READY"
	// DataRequestCompleted — выгрузка: срок архива истёк; удаление: данные
	// удалены.
	DataRequestCompleted DataRequestStatus = "COMPLETED"
	// DataRequestFailed — исполнение прервано, причина записана.
	DataRequestFailed DataRequestStatus = "FAILED"
)

// Active — заявка ещё исполняется: новую заявку того же вида не
// создают, а возвращают эту.
func (s DataRequestStatus) Active() bool {
	return s == DataRequestPending || s == DataRequestInProgress
}

// Terminal — заявка завершена и больше не меняется.
func (s DataRequestStatus) Terminal() bool {
	return s == DataRequestCompleted || s == DataRequestFailed
}

// DataRequest — заявка организации на выгрузку или удаление данных
// (06-data-contracts.md, раздел 4.1, DATA_REQUESTS; 10e/11). Заявка
// переживает удаление данных организации (FR-48): в ней нет персональных
// данных, кроме идентификатора заявителя, который при удалении
// обезличивается.
type DataRequest struct {
	ID       uuid.UUID
	TenantID uuid.UUID
	Kind     DataRequestKind
	Status   DataRequestStatus
	// RequestedBy — заявитель (Owner); uuid.Nil — обезличен.
	RequestedBy uuid.UUID
	// ExportURI — адрес архива выгрузки в объектном хранилище
	// (s3://бакет/ключ); ссылку с ограниченным сроком по нему выдаёт
	// Gateway при чтении. Пусто — архива нет.
	ExportURI string
	// ExportExpiresAt — до какого момента архив хранится; нулевое — архива
	// нет.
	ExportExpiresAt time.Time
	FailureReason   string
	RequestedAt     time.Time
	DueAt           time.Time
	// CompletedAt — исполнение завершено (READY выгрузки, COMPLETED,
	// FAILED); нулевое — нет.
	CompletedAt time.Time
	UpdatedAt   time.Time
}

// NewDataRequest — новая заявка организации в состоянии PENDING со сроком
// 30 дней.
func NewDataRequest(id, tenantID uuid.UUID, kind DataRequestKind, requestedBy uuid.UUID, now time.Time) DataRequest {
	now = now.UTC()
	return DataRequest{ID: id, TenantID: tenantID, Kind: kind, Status: DataRequestPending, RequestedBy: requestedBy,
		RequestedAt: now, DueAt: now.Add(OrganizationRequestTerm), UpdatedAt: now}
}

// DataRequestUpdate — изменение состояния заявки исполнителем
// (UpdateDataRequestStatus).
type DataRequestUpdate struct {
	Status DataRequestStatus
	// ExportURI, ExportExpiresAt — при переходе выгрузки в READY.
	ExportURI       string
	ExportExpiresAt time.Time
	FailureReason   string
}

// Apply переводит заявку в новое состояние. Повтор того же состояния —
// без изменений и без ошибки (changed = false): исполнитель повторяет
// шаги после отказа (river, at-least-once). Недопустимый переход —
// ErrDataRequestTransition.
func (r *DataRequest) Apply(u DataRequestUpdate, now time.Time) (changed bool, err error) {
	if u.Status == r.Status {
		return false, nil
	}
	if !r.allowed(u.Status) {
		return false, fmt.Errorf("%w: %s → %s (%s)", ErrDataRequestTransition, r.Status, u.Status, r.Kind)
	}
	now = now.UTC()
	switch u.Status {
	case DataRequestReady:
		if u.ExportURI == "" || u.ExportExpiresAt.IsZero() {
			return false, fmt.Errorf("%w: готовой выгрузке нужны адрес архива и срок", ErrDataRequestTransition)
		}
		r.ExportURI, r.ExportExpiresAt, r.CompletedAt = u.ExportURI, u.ExportExpiresAt.UTC(), now
	case DataRequestCompleted:
		if r.CompletedAt.IsZero() {
			r.CompletedAt = now
		}
	case DataRequestFailed:
		r.FailureReason, r.CompletedAt = u.FailureReason, now
	case DataRequestInProgress:
		r.FailureReason = ""
	case DataRequestPending:
		// В ожидание заявка не возвращается: allowed такого перехода не даёт.
	}
	r.Status, r.UpdatedAt = u.Status, now
	return true, nil
}

// allowed — допустимые переходы (10e/11, statusSemantics):
//
//	PENDING → IN_PROGRESS | FAILED
//	IN_PROGRESS → READY (выгрузка) | COMPLETED (удаление) | FAILED
//	READY → COMPLETED (срок архива истёк) | FAILED
func (r *DataRequest) allowed(to DataRequestStatus) bool {
	switch r.Status {
	case DataRequestPending:
		return to == DataRequestInProgress || to == DataRequestFailed
	case DataRequestInProgress:
		switch to {
		case DataRequestReady:
			return r.Kind == DataRequestExport
		case DataRequestCompleted:
			return r.Kind == DataRequestDeletion
		case DataRequestFailed:
			return true
		case DataRequestPending, DataRequestInProgress:
			return false
		}
	case DataRequestReady:
		return to == DataRequestCompleted || to == DataRequestFailed
	case DataRequestCompleted, DataRequestFailed:
		// Завершённая заявка не меняется.
		return false
	}
	return false
}
