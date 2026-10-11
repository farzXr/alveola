// Package httpx — то, что стандартной библиотеке HTTP не хватает и что
// пишется один раз (13a-technology-stack.md, раздел 3.1): сцепление
// middleware и группы маршрутов, RequestID, Recoverer, доверенный
// X-Forwarded-For, трассировка с именем спана из r.Pattern и журнал
// запросов. Здесь же — интерфейс ProblemWriter: тело ошибки RFC 9457
// формирует его единственная реализация в Gateway
// (internal/gateway/adapter/httpin/problem), а platform не импортирует
// модули (go-module-structure.md, раздел 2.3).
//
// Порядок middleware (00-conventions.md, раздел 14):
//
//	Recoverer → RequestID → Trace (otelhttp) → AccessLog →
//	аутентификация → контекст организации → обработчик
package httpx
