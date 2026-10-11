package httpx

import "net/http"

// ProblemWriter формирует ответ об ошибке в формате RFC 9457
// (application/problem+json) по виду ошибки из platform/apperr.
//
// Реализация — единственная, в Gateway
// (internal/gateway/adapter/httpin/problem.Mapper): одно место, где
// вид ошибки становится кодом и телом, делает невозможным ответ 403
// там, где политика требует 404 (FR-51). Пакет httpx объявляет только
// интерфейс: platform не импортирует модули (go-module-structure.md,
// раздел 2.3).
type ProblemWriter interface {
	Write(w http.ResponseWriter, r *http.Request, err error)
}

// ProblemWriterFunc — функция как ProblemWriter (тесты, временные
// заглушки в тестах других пакетов).
type ProblemWriterFunc func(w http.ResponseWriter, r *http.Request, err error)

// Write вызывает f.
func (f ProblemWriterFunc) Write(w http.ResponseWriter, r *http.Request, err error) { f(w, r, err) }
