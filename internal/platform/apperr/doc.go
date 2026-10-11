// Package apperr — виды ошибок на границе модуля и их отображение в
// коды HTTP и gRPC (00-conventions.md, раздел 8).
//
// Модуль объявляет доменные ошибки значениями-сигналами в своём domain;
// на границе модуля (app, адаптер) ошибка получает вид:
//
//	if errors.Is(err, domain.ErrDeviceNotFound) {
//		return apperr.Wrap(apperr.NotFound, err)
//	}
//
// Вид определяет только код ответа. Тело RFC 9457 формирует
// единственная реализация httpx.ProblemWriter в Gateway
// (internal/gateway/adapter/httpin/problem): здесь нет ни текстов, ни
// значений type.
package apperr
