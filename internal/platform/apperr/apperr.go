package apperr

import (
	"errors"
	"net/http"
	"time"

	"google.golang.org/grpc/codes"
)

// Kind — вид ошибки (00-conventions.md, раздел 8). Нулевое значение —
// Internal: ошибка, которой забыли присвоить вид, отображается в 500, а
// не в успешный или «безопасный» ответ.
type Kind uint8

// Виды ошибок. Порядок значений не важен для внешних контрактов: наружу
// уходят только коды HTTP и gRPC.
const (
	// Internal — всё остальное.
	Internal Kind = iota
	// NotFound — ресурса нет или он вне области действия (FR-51). Для
	// чужого и несуществующего ресурса ответ обязан совпадать.
	NotFound
	// Invalid — нарушена валидация входа.
	Invalid
	// Conflict — нарушен инвариант (последний Owner, площадка со ссылками).
	Conflict
	// Forbidden — ресурс в области действия, операция не разрешена.
	Forbidden
	// Unauthenticated — нет сессии или токена.
	Unauthenticated
	// StepUpRequired — нужно (повторное) подтверждение второго фактора (FR-2a).
	StepUpRequired
	// QuotaExceeded — исчерпан лимит тарифа (FR-11a).
	QuotaExceeded
	// RateLimited — ограничение частоты (FR-14a).
	RateLimited
	// Unavailable — недоступна зависимость, в том числе движок
	// авторизации (R-7).
	Unavailable
	// BadRequest — запрос синтаксически некорректен: неверный тип или
	// формат значения параметра, неразбираемое тело (ответ BadRequest
	// контракта, R0.3.7). Нарушение смысловых ограничений — Invalid (422).
	BadRequest
	// TenantSuspended — организация приостановлена за неоплату либо
	// ожидает удаления: изменяющие операции не выполняются, чтение и
	// оплата доступны (10a/05-tenant-context.puml, statusCheckRule; R0.4.2).
	TenantSuspended
	// TenantBlocked — организация заблокирована администратором платформы
	// (FR-33): операции не выполняются, кроме выгрузки собственных данных.
	TenantBlocked
	// PreconditionFailed — версия ресурса не совпала с If-Match: ресурс
	// изменён другим запросом (ответ PreconditionFailed контракта, 412;
	// изменение правила, R0.7.1). В gRPC — Aborted: конфликт параллельных
	// изменений, который клиент разрешает перечитыванием и повтором, а не
	// FailedPrecondition — тот означает состояние, которое повтор не
	// исправит.
	PreconditionFailed
	// PreconditionRequired — изменение ресурса с обязательным If-Match
	// пришло без него (ответ PreconditionRequired контракта, 428;
	// 05-api-contracts-overview.md, раздел 2.10; R1.3.5). В gRPC —
	// FailedPrecondition: повтор того же запроса не поможет, нужна версия.
	PreconditionRequired
	// PlanFeatureUnavailable — функция недоступна организации: её нет в
	// тарифе либо она ещё не включена организации признаком
	// функциональности (ответ PlanFeatureUnavailable контракта, 403
	// plan-feature-unavailable; федерация корпоративного провайдера
	// идентификации, R1.8.3). Отличается от Forbidden: права у
	// пользователя есть, нет возможности у организации.
	PlanFeatureUnavailable
)

// kinds — единственная таблица отображения (00-conventions.md, раздел 8).
var kinds = [...]struct {
	name string
	http int
	grpc codes.Code
}{
	Internal:           {"Internal", http.StatusInternalServerError, codes.Internal},
	NotFound:           {"NotFound", http.StatusNotFound, codes.NotFound},
	Invalid:            {"Invalid", http.StatusUnprocessableEntity, codes.InvalidArgument},
	Conflict:           {"Conflict", http.StatusConflict, codes.FailedPrecondition},
	Forbidden:          {"Forbidden", http.StatusForbidden, codes.PermissionDenied},
	Unauthenticated:    {"Unauthenticated", http.StatusUnauthorized, codes.Unauthenticated},
	StepUpRequired:     {"StepUpRequired", http.StatusUnauthorized, codes.Unauthenticated},
	QuotaExceeded:      {"QuotaExceeded", http.StatusTooManyRequests, codes.ResourceExhausted},
	RateLimited:        {"RateLimited", http.StatusTooManyRequests, codes.ResourceExhausted},
	Unavailable:        {"Unavailable", http.StatusServiceUnavailable, codes.Unavailable},
	BadRequest:         {"BadRequest", http.StatusBadRequest, codes.InvalidArgument},
	TenantSuspended:    {"TenantSuspended", http.StatusForbidden, codes.PermissionDenied},
	TenantBlocked:      {"TenantBlocked", http.StatusForbidden, codes.PermissionDenied},
	PreconditionFailed: {"PreconditionFailed", http.StatusPreconditionFailed, codes.Aborted},
	PreconditionRequired: {"PreconditionRequired", http.StatusPreconditionRequired,
		codes.FailedPrecondition},
	PlanFeatureUnavailable: {"PlanFeatureUnavailable", http.StatusForbidden, codes.PermissionDenied},
}

func (k Kind) valid() bool { return int(k) < len(kinds) }

// String — имя вида, как в таблице соглашений.
func (k Kind) String() string {
	if !k.valid() {
		return "Internal"
	}
	return kinds[k].name
}

// HTTPStatus — код ответа HTTP.
func (k Kind) HTTPStatus() int {
	if !k.valid() {
		return http.StatusInternalServerError
	}
	return kinds[k].http
}

// GRPCCode — код ответа gRPC.
func (k Kind) GRPCCode() codes.Code {
	if !k.valid() {
		return codes.Internal
	}
	return kinds[k].grpc
}

// Violation — нарушение правила валидации одного поля. Gateway
// превращает перечень в поле errors тела ValidationProblem.
type Violation struct {
	// Pointer — JSON Pointer на поле запроса (RFC 6901): "/value".
	Pointer string
	// Detail — пояснение для человека.
	Detail string
	// Code — машиночитаемый код нарушения: "out-of-range".
	Code string
}

// Error — ошибка с видом. Причина доступна через errors.Is/As.
type Error struct {
	Kind Kind
	// Err — причина: доменная ошибка-сигнал или ошибка библиотеки.
	Err error
	// Violations — нарушения валидации; только для Invalid.
	Violations []Violation
	// Detail — пояснение для клиента вместо общего текста вида: причина
	// отказа, которую клиент показывает пользователю («нельзя понизить
	// последнего владельца», R0.4.9). Для NotFound не используется:
	// ответ для чужого и несуществующего ресурса обязан совпадать
	// (00-conventions.md, раздел 8). Персональных данных и
	// идентификаторов в нём нет.
	Detail string
	// Quota — исчерпанный предел тарифа; только для QuotaExceeded
	// (FR-11a: отказ «с указанием текущего и предельного значения»,
	// R0.4.11). Gateway выводит его в поле quota ответа 429.
	Quota *Quota
	// RateLimit — состояние ограничения частоты; только для RateLimited
	// (R0.5.3). Gateway выводит его в заголовки ответа 429 Retry-After и
	// X-RateLimit-* (контракт, ответ TooManyRequests).
	RateLimit *RateLimit
	// Window — допустимое окно запроса истории; только для BadRequest
	// (FR-25, R0.6.6). Gateway выводит его в поля allowedResolution и
	// maxWindowSeconds ответа 400 (схема HistoryRangeProblem).
	Window *Window
	// References — ресурсы, которые удерживают удаляемый объект; только
	// для Conflict (FR-59: удаление площадки с закреплёнными устройствами
	// или правилами площадки, R1.3.5). Gateway выводит их в поле
	// blockingReferences ответа 409 site-not-empty: перечень, а не
	// счётчик, — иначе пользователь не знает, что открепить.
	References []Reference
}

// Reference — ресурс, удерживающий объект: тип (значение перечня
// контракта: device, rule) и идентификатор.
type Reference struct {
	Type string
	ID   string
}

// Window — отказ по ширине окна истории: наиболее подробное разрешение,
// в которое запрошенное окно укладывается, и наибольшая ширина окна
// запрошенного разрешения. Разрешение — значение перечня контракта (raw,
// hour, day).
type Window struct {
	AllowedResolution string
	MaxWindow         time.Duration
}

// RateLimit — состояние ограничения частоты для заголовков ответа:
// предел окна, остаток, момент сброса и через сколько повторить.
type RateLimit struct {
	Limit      int
	Remaining  int
	ResetAt    time.Time
	RetryAfter time.Duration
}

// Quota — исчерпанный предел тарифа: ресурс, занятое и предел. Ресурс —
// значение перечня контракта (devices, users, sites): механизм общий для
// всех пределов тарифа.
type Quota struct {
	Resource string
	// Current — занято сейчас; Limit — действующий предел (тариф с учётом
	// индивидуального расширения).
	Current int32
	Limit   int32
}

func (e *Error) Error() string {
	if e.Err == nil {
		return e.Kind.String()
	}
	return e.Kind.String() + ": " + e.Err.Error()
}

// Unwrap открывает причину для errors.Is и errors.As.
func (e *Error) Unwrap() error { return e.Err }

// Wrap присваивает ошибке вид. Wrap(kind, nil) возвращает nil, чтобы
// конструкция `return apperr.Wrap(apperr.Internal, err)` не превращала
// успех в ошибку.
func Wrap(kind Kind, err error) error {
	if err == nil {
		return nil
	}
	return &Error{Kind: kind, Err: err}
}

// New создаёт ошибку вида kind с сообщением msg (для журнала, не для
// клиента).
func New(kind Kind, msg string) error {
	return &Error{Kind: kind, Err: errors.New(msg)}
}

// InvalidInput — ошибка вида Invalid с перечнем нарушений.
func InvalidInput(violations ...Violation) error {
	return &Error{Kind: Invalid, Err: errors.New("нарушена валидация входа"), Violations: violations}
}

// Explained — ошибка вида kind с причиной err и пояснением для клиента
// detail (Error.Detail).
func Explained(kind Kind, err error, detail string) error {
	if err == nil {
		return nil
	}
	return &Error{Kind: kind, Err: err, Detail: detail}
}

// DetailOf возвращает пояснение для клиента из ближайшего *Error.
func DetailOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Detail
	}
	return ""
}

// OverQuota — ошибка вида QuotaExceeded: исчерпан предел q, причина err
// (для журнала), пояснение для клиента detail.
func OverQuota(q Quota, err error, detail string) error {
	if err == nil {
		err = errors.New("исчерпан предел тарифа")
	}
	return &Error{Kind: QuotaExceeded, Err: err, Detail: detail, Quota: &q}
}

// QuotaOf возвращает исчерпанный предел из ближайшего *Error; false — его
// нет.
func QuotaOf(err error) (Quota, bool) {
	var e *Error
	if errors.As(err, &e) && e.Quota != nil {
		return *e.Quota, true
	}
	return Quota{}, false
}

// TooWide — ошибка вида BadRequest: окно запроса истории шире
// допустимого (FR-25: разрешение не понижается молча, отказ указывает
// допустимое). Причина err — для журнала, detail — для клиента.
func TooWide(w Window, err error, detail string) error {
	if err == nil {
		err = errors.New("окно запроса шире допустимого")
	}
	return &Error{Kind: BadRequest, Err: err, Detail: detail, Window: &w}
}

// WindowOf возвращает допустимое окно из ближайшего *Error; false — его
// нет.
func WindowOf(err error) (Window, bool) {
	var e *Error
	if errors.As(err, &e) && e.Window != nil {
		return *e.Window, true
	}
	return Window{}, false
}

// Limited — ошибка вида RateLimited: превышено ограничение частоты rl,
// причина err (для журнала).
func Limited(rl RateLimit, err error) error {
	if err == nil {
		err = errors.New("превышено ограничение частоты")
	}
	return &Error{Kind: RateLimited, Err: err, RateLimit: &rl}
}

// RateLimitOf возвращает состояние ограничения частоты из ближайшего
// *Error; false — его нет.
func RateLimitOf(err error) (RateLimit, bool) {
	var e *Error
	if errors.As(err, &e) && e.RateLimit != nil {
		return *e.RateLimit, true
	}
	return RateLimit{}, false
}

// Blocked — ошибка вида Conflict: объект удерживают ресурсы refs (FR-59),
// причина err — для журнала, detail — для клиента.
func Blocked(refs []Reference, err error, detail string) error {
	if err == nil {
		err = errors.New("объект удерживают ссылки")
	}
	return &Error{Kind: Conflict, Err: err, Detail: detail, References: refs}
}

// ReferencesOf возвращает удерживающие ресурсы из ближайшего *Error;
// false — их нет.
func ReferencesOf(err error) ([]Reference, bool) {
	var e *Error
	if errors.As(err, &e) && len(e.References) > 0 {
		return e.References, true
	}
	return nil, false
}

// KindOf возвращает вид ошибки: ближайший *Error в цепочке. Ошибка без
// вида — Internal, как и nil-значение типа Kind.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return Internal
}

// ViolationsOf возвращает нарушения валидации из ближайшего *Error.
func ViolationsOf(err error) []Violation {
	var e *Error
	if errors.As(err, &e) {
		return e.Violations
	}
	return nil
}

// Is сообщает, что err имеет вид kind.
func Is(err error, kind Kind) bool {
	return err != nil && KindOf(err) == kind
}

// KindByName — вид по имени таблицы (Kind.String): вид ошибки переносится
// через границу процесса именем, потому что порядок значений Kind не
// контракт (R2.5.1). false — имя неизвестно: вызываемый сервис новее и
// ввёл вид, которого здесь нет.
func KindByName(name string) (Kind, bool) {
	for k := range kinds {
		if kinds[k].name == name {
			return Kind(k), true // #nosec G115 -- индекс таблицы меньше 256
		}
	}
	return Internal, false
}
