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
	// ErrConfirmationPhrase — фраза подтверждения удаления не совпала с
	// названием организации (tenant.proto, confirmation_phrase: «защита от
	// случайного вызова»).
	ErrConfirmationPhrase = errors.New("tenant: фраза подтверждения не совпадает с названием организации")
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

// Сроки заявок субъекта персональных данных (FR-48a; 152-ФЗ, ст. 14 и
// 21): сведения об обработке — не позднее 10 рабочих дней, уничтожение —
// 30 дней. Срок течёт со дня, следующего за получением запроса (ГК РФ,
// ст. 191), поэтому десятый рабочий день при подаче в воскресенье —
// пятница через 12 календарных дней, в субботу — через 13, в будни —
// через 14; праздники срок только удлиняют. Срок выгрузки — 12
// календарных дней от момента подачи: он не позже законного при подаче в
// любой день недели и час в любом часовом поясе. 14 календарных дней
// при подаче в выходной законный срок превышали бы.
const (
	SubjectExportTerm   = 12 * 24 * time.Hour
	SubjectDeletionTerm = 30 * 24 * time.Hour
)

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

// DeletionStepStatus — состояние шага саги удаления; значения —
// alveola.tenant.v1.DeletionStepStatus без префикса.
type DeletionStepStatus string

// Состояния шага.
const (
	DeletionStepPending DeletionStepStatus = "PENDING"
	DeletionStepDone    DeletionStepStatus = "DONE"
	DeletionStepFailed  DeletionStepStatus = "FAILED"
	// DeletionStepSkipped — шаг неприменим (движок авторизации встроенный,
	// хранилище архивов не настроено).
	DeletionStepSkipped DeletionStepStatus = "SKIPPED"
)

// DeletionStep — шаг саги удаления (tenant.proto, DeletionStep): владелец
// данных, состояние, попытки, момент завершения, причина последнего
// отказа. Состав и порядок шагов задаёт исполнитель (Scheduler, 10k/07),
// заявка их хранит и отдаёт клиенту (FR-48).
type DeletionStep struct {
	Owner         string             `json:"owner"`
	Status        DeletionStepStatus `json:"status"`
	Attempts      int32              `json:"attempts"`
	CompletedAt   *time.Time         `json:"completed_at"`
	FailureReason string             `json:"failure_reason"`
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
	// Steps — шаги саги удаления (R1.5.3); у выгрузки пусто.
	Steps []DeletionStep
	// SubjectUserID — субъект персональных данных, чья заявка (FR-48a,
	// R1.5.5); uuid.Nil — заявка организации.
	SubjectUserID uuid.UUID
}

// NewSubjectDataRequest — заявка субъекта userID на выгрузку либо
// уничтожение его данных (FR-48a): PENDING, заявитель — сам субъект, срок
// — SubjectExportTerm либо SubjectDeletionTerm.
func NewSubjectDataRequest(id, tenantID uuid.UUID, kind DataRequestKind, userID uuid.UUID, now time.Time) DataRequest {
	r := NewDataRequest(id, tenantID, kind, userID, now)
	r.SubjectUserID = userID
	term := SubjectDeletionTerm
	if kind == DataRequestExport {
		term = SubjectExportTerm
	}
	r.DueAt = r.RequestedAt.Add(term)
	return r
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
	// Steps — шаги саги удаления (R1.5.3): заменяют сохранённые; nil —
	// шаги не меняются.
	Steps []DeletionStep
}

// Apply переводит заявку в новое состояние. Повтор того же состояния —
// без изменений и без ошибки (changed = false): исполнитель повторяет
// шаги после отказа (river, at-least-once). Недопустимый переход —
// ErrDataRequestTransition.
func (r *DataRequest) Apply(u DataRequestUpdate, now time.Time) (changed bool, err error) {
	if u.Steps != nil && r.Kind == DataRequestDeletion && !r.Status.Terminal() {
		r.Steps, r.UpdatedAt, changed = u.Steps, now.UTC(), true
	}
	if u.Status == r.Status {
		return changed, nil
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
		if r.Kind == DataRequestDeletion {
			// Заявка переживает удаление организации (FR-48), заявитель —
			// нет: идентификатор пользователя удалённой организации
			// обезличивается, как у исключённого участника (10e/11,
			// survivesDeletionRule).
			r.RequestedBy = uuid.Nil
		}
	case DataRequestFailed:
		r.FailureReason, r.CompletedAt = u.FailureReason, now
	case DataRequestInProgress:
		if r.Status == DataRequestFailed && u.Steps == nil {
			// Возобновление (alveola data retry): шаги с отказом снова
			// ожидают, выполненные остаются выполненными.
			r.Steps = resumedSteps(r.Steps)
		}
		r.FailureReason, r.CompletedAt = "", time.Time{}
	case DataRequestPending:
		// В ожидание заявка не возвращается: allowed такого перехода не даёт.
	}
	r.Status, r.UpdatedAt = u.Status, now
	return true, nil
}

// Replay — заявка на удаление после восстановления резервной копии
// (R1.5.4): копия могла вернуть удалённые строки, и шаги, отмеченные
// выполненными, исполняются заново; заявка с отказом снова исполняется.
// Исполненная заявка и выгрузка не меняются (changed = false).
func (r *DataRequest) Replay(now time.Time) (changed bool) {
	if r.Kind != DataRequestDeletion || r.Status == DataRequestCompleted {
		return false
	}
	if r.Status == DataRequestFailed {
		r.Status = DataRequestInProgress
	}
	r.Steps, r.FailureReason, r.CompletedAt, r.UpdatedAt = []DeletionStep{}, "", time.Time{}, now.UTC()
	return true
}

// resumedSteps — шаги возобновлённой заявки: FAILED → PENDING без
// причины отказа; число попыток сохраняется.
func resumedSteps(steps []DeletionStep) []DeletionStep {
	out := make([]DeletionStep, len(steps))
	for i, st := range steps {
		if st.Status == DeletionStepFailed {
			st.Status, st.FailureReason = DeletionStepPending, ""
		}
		out[i] = st
	}
	return out
}

// allowed — допустимые переходы (10e/11, statusSemantics):
//
//	PENDING → IN_PROGRESS | FAILED
//	IN_PROGRESS → READY (выгрузка) | COMPLETED (удаление) | FAILED
//	READY → COMPLETED (срок архива истёк) | FAILED
//	FAILED → IN_PROGRESS (только удаление: возобновление, R1.5.3)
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
	case DataRequestFailed:
		// Прерванное удаление возобновляется (alveola data retry, R1.5.3):
		// сага идёт только вперёд, и отказ шага означает повтор (10k/07,
		// sagaRule) — обязанность удалить данные с отказом не исчезает.
		// Прерванную выгрузку Owner запрашивает заново.
		return to == DataRequestInProgress && r.Kind == DataRequestDeletion
	case DataRequestCompleted:
		// Исполненная заявка не меняется.
		return false
	}
	return false
}
