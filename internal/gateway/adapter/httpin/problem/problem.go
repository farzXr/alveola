// Package problem — единственное место, где ошибка становится ответом
// HTTP формата RFC 9457 (00-conventions.md, раздел 8; C4 L4
// 10a/13-error-mapper.puml). Реализует httpx.ProblemWriter.
//
// Значения type — из закрытого каталога схемы Problem в alveola-api.yaml;
// новое значение — изменение контракта, а не этого файла.
//
// Задача R0.2.3 вводит отображение вида ошибки (platform/apperr) в тело,
// R0.5.3 — заголовки Retry-After и X-RateLimit-* ответа 429 rate-limited,
// R0.10.8 — Retry-After ответа 503 (UnavailableRetryAfter), R1.5.3 —
// WWW-Authenticate ответа 401 с параметрами повторной аутентификации
// (RFC 9470), когда второй фактор проверяет сам обработчик операции.
// Время ответа 404 привязки устройства выравнивает модуль device
// (binding.FailureFloor, R0.5.2); общий TimingEqualizer и заголовок
// WWW-Authenticate добавляются вместе с эндпоинтами, которым они нужны.
package problem

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/trace"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/httpx"
)

// TypeBase — префикс значений type каталога Problem.
const TypeBase = "https://api.alveola.ru/problems/"

// ContentType — тип тела ответа об ошибке (RFC 9457).
const ContentType = "application/problem+json"

// Problem — тело ответа об ошибке (схемы Problem и ValidationProblem).
type Problem struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail,omitempty"`
	Instance string `json:"instance,omitempty"`
	// TraceID связывает обращение пользователя с трассой и журналом.
	TraceID string       `json:"traceId,omitempty"`
	Errors  []FieldError `json:"errors,omitempty"`
	// Quota — исчерпанный предел тарифа (схема QuotaProblem): только у
	// quota-exceeded (FR-11a, R0.4.11).
	Quota *Quota `json:"quota,omitempty"`
	// AllowedResolution, MaxWindowSeconds — допустимое окно истории (схема
	// HistoryRangeProblem): только у bad-request запроса истории (FR-25,
	// R0.6.6) — клиент перезапрашивает, а не угадывает.
	AllowedResolution string `json:"allowedResolution,omitempty"`
	MaxWindowSeconds  int64  `json:"maxWindowSeconds,omitempty"`
	// BlockingReferences — что удерживает удаляемую площадку (схема
	// SiteDeleteConflict): только у site-not-empty (FR-59, R1.3.5).
	BlockingReferences []BlockingReference `json:"blockingReferences,omitempty"`
}

// BlockingReference — элемент blockingReferences схемы SiteDeleteConflict.
type BlockingReference struct {
	ResourceType string `json:"resourceType"`
	ResourceID   string `json:"resourceId"`
}

// Quota — поле quota схемы QuotaProblem: ресурс, занятое и предел.
type Quota struct {
	Resource string `json:"resource"`
	Current  int32  `json:"current"`
	Limit    int32  `json:"limit"`
}

// FieldError — элемент errors схемы ValidationProblem.
type FieldError struct {
	Pointer string `json:"pointer"`
	Detail  string `json:"detail"`
	Code    string `json:"code,omitempty"`
}

// template — неизменяемая часть ответа для вида ошибки.
type template struct {
	slug   string
	title  string
	detail string
}

// templates — отображение вида в тело. Код ответа берётся из
// apperr.Kind.HTTPStatus: таблица кодов одна, в platform/apperr.
//
// Detail для NotFound одинаков для несуществующего и чужого ресурса и
// не содержит идентификатора (FR-51, tenant-isolation.md, раздел 6).
// Unavailable отображается в authz-unavailable: в каталоге контракта это
// единственный тип для 503.
var templates = map[apperr.Kind]template{
	apperr.NotFound:        {"not-found", "Ресурс не найден", "Ресурс не найден или недоступен."},
	apperr.Invalid:         {"validation-failed", "Ошибка валидации", "Запрос содержит недопустимые значения."},
	apperr.Conflict:        {"conflict", "Конфликт состояния", "Операция нарушает ограничение."},
	apperr.Forbidden:       {"forbidden", "Доступ запрещён", "Операция не разрешена."},
	apperr.Unauthenticated: {"unauthorized", "Требуется вход", "Сессия отсутствует или истекла."},
	apperr.StepUpRequired:  {"unauthorized", "Требуется подтверждение", "Нужно подтвердить вход вторым фактором."},
	apperr.QuotaExceeded:   {"quota-exceeded", "Исчерпан лимит тарифа", "Лимит тарифа исчерпан."},
	apperr.RateLimited:     {"rate-limited", "Слишком много запросов", "Повторите запрос позже."},
	apperr.Unavailable:     {"authz-unavailable", "Сервис временно недоступен", "Повторите запрос позже."},
	apperr.Internal:        {"internal", "Внутренняя ошибка", "Произошла внутренняя ошибка."},
	apperr.BadRequest:      {"bad-request", "Некорректный запрос", "Неверный формат параметра или тела запроса."},
	apperr.TenantSuspended: {"tenant-suspended", "Организация приостановлена", "Изменения недоступны до возобновления обслуживания."},
	apperr.TenantBlocked:   {"tenant-blocked", "Организация заблокирована", "Обслуживание организации заблокировано."},
	apperr.PreconditionFailed: {"precondition-failed", "Ресурс изменён",
		"Ресурс изменён другим запросом: перечитайте его и повторите изменение."},
	apperr.PreconditionRequired: {"precondition-required", "Требуется версия ресурса",
		"Изменение требует заголовка If-Match со значением ETag последнего чтения ресурса."},
	apperr.PlanFeatureUnavailable: {"plan-feature-unavailable", "Функция недоступна",
		"Функция недоступна на тарифе организации или ещё не включена для неё."},
}

// siteNotEmpty — тип конфликта с перечнем удерживающих ресурсов (схема
// SiteDeleteConflict): в каталоге Problem это единственный такой
// конфликт — удаление площадки со ссылками (FR-59).
const siteNotEmpty = "site-not-empty"

// Mapper формирует ответ об ошибке.
type Mapper struct {
	logger *slog.Logger
}

// New возвращает Mapper. Ошибки вида Internal и Unavailable пишутся в
// журнал: в тело ответа их текст не попадает.
func New(logger *slog.Logger) *Mapper {
	return &Mapper{logger: logger}
}

var _ httpx.ProblemWriter = (*Mapper)(nil)

// Build возвращает тело ответа для ошибки err в контексте запроса r.
func (m *Mapper) Build(r *http.Request, err error) Problem {
	kind := apperr.KindOf(err)
	tpl, ok := templates[kind]
	if !ok {
		kind, tpl = apperr.Internal, templates[apperr.Internal]
	}
	p := Problem{
		Type:   TypeBase + tpl.slug,
		Title:  tpl.title,
		Status: kind.HTTPStatus(),
		Detail: tpl.detail,
	}
	// Пояснение причины (apperr.Explained) заменяет общий текст вида —
	// кроме NotFound: ответ для чужого и несуществующего ресурса обязан
	// совпадать по detail (FR-51), и пояснение там не показывается
	// никогда.
	if d := apperr.DetailOf(err); d != "" && kind != apperr.NotFound {
		p.Detail = d
	}
	if sc := trace.SpanContextFromContext(r.Context()); sc.IsValid() {
		p.TraceID = sc.TraceID().String()
	}
	if q, ok := apperr.QuotaOf(err); ok && kind == apperr.QuotaExceeded {
		p.Quota = &Quota{Resource: q.Resource, Current: q.Current, Limit: q.Limit}
	}
	if w, ok := apperr.WindowOf(err); ok && kind == apperr.BadRequest {
		p.AllowedResolution = w.AllowedResolution
		p.MaxWindowSeconds = int64(w.MaxWindow.Seconds())
	}
	if refs, ok := apperr.ReferencesOf(err); ok && kind == apperr.Conflict {
		p.Type = TypeBase + siteNotEmpty
		p.Title = "Площадка используется"
		for _, ref := range refs {
			p.BlockingReferences = append(p.BlockingReferences, BlockingReference{ResourceType: ref.Type, ResourceID: ref.ID})
		}
	}
	for _, v := range apperr.ViolationsOf(err) {
		p.Errors = append(p.Errors, FieldError{Pointer: v.Pointer, Detail: v.Detail, Code: v.Code})
	}
	return p
}

// rateLimitHeaders — заголовки ответа 429 rate-limited (контракт, ответ
// TooManyRequests; 10a/08, Verdict.WriteHeaders): Retry-After — секунды
// до повтора, округлённые вверх и не меньше одной (0 значил бы
// «немедленно»); X-RateLimit-Limit, X-RateLimit-Remaining — предел и
// остаток окна; X-RateLimit-Reset — Unix-время сброса. У исчерпанного
// предела тарифа (quota-exceeded) их нет: ожидание не поможет.
func rateLimitHeaders(h http.Header, rl apperr.RateLimit) {
	retry := max(int64((rl.RetryAfter+time.Second-1)/time.Second), 1)
	h.Set("Retry-After", strconv.FormatInt(retry, 10))
	h.Set("X-RateLimit-Limit", strconv.Itoa(rl.Limit))
	h.Set("X-RateLimit-Remaining", strconv.Itoa(max(rl.Remaining, 0)))
	if !rl.ResetAt.IsZero() {
		h.Set("X-RateLimit-Reset", strconv.FormatInt((rl.ResetAt.UnixMilli()+999)/1000, 10))
	}
}

// UnavailableRetryAfter — через сколько секунд повторить запрос после 503
// authz-unavailable (R0.10.8). Контракт (ответ ServiceUnavailable,
// 05-api-contracts-overview.md) требует Retry-After: без
// него клиент не отличает временный отказ инфраструктуры от постоянного
// и либо повторяет немедленно, нагружая восстанавливающуюся зависимость,
// либо не повторяет вовсе. Значения контракт не задаёт; 5 с — порядок
// восстановления соединения с источником ролей (PostgreSQL на R0, движок
// прав с R1) и не дольше, чем пользователь ждёт ответа экрана.
const UnavailableRetryAfter = 5

// Write пишет ответ об ошибке err.
func (m *Mapper) Write(w http.ResponseWriter, r *http.Request, err error) {
	p := m.Build(r, err)
	if p.Status >= http.StatusInternalServerError {
		m.logger.ErrorContext(r.Context(), "ошибка обработки запроса",
			"kind", apperr.KindOf(err).String(), "err", err)
	}
	w.Header().Set("Content-Type", ContentType)
	w.Header().Set("Cache-Control", "no-store")
	if rl, ok := apperr.RateLimitOf(err); ok && apperr.KindOf(err) == apperr.RateLimited {
		rateLimitHeaders(w.Header(), rl)
	}
	if apperr.KindOf(err) == apperr.Unavailable {
		w.Header().Set("Retry-After", strconv.Itoa(UnavailableRetryAfter))
	}
	if c, ok := authn.ChallengeOf(err); ok && apperr.KindOf(err) == apperr.StepUpRequired {
		w.Header().Set("WWW-Authenticate", c.WWWAuthenticate())
	}
	w.WriteHeader(p.Status)
	if err := json.NewEncoder(w).Encode(p); err != nil {
		// Заголовки отправлены: клиент закрыл соединение, сообщать некому.
		return
	}
}
