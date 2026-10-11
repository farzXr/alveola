package httpin

import (
	"errors"

	"alveola/internal/platform/apperr"
)

// ErrNotImplemented — операция контракта ещё не реализована
// (00-conventions.md, раздел 14). Для клиента — ответ 404 not-found:
// каталог Problem закрыт и типа для 501 не содержит, ни одна операция
// контракта 501 не объявляет, а для клиента нереализованная операция
// неотличима от отсутствующего пути — до R0.3.7 слушатель так и отвечал.
// В журнал запроса ответ попадает с operationId (problem.Mapper пишет
// 4xx без подробностей, поэтому предупреждение пишет Handler).
var ErrNotImplemented = errors.New("операция не реализована")

// NotImplementedError — отказ нереализованной операции с её operationId.
type NotImplementedError struct{ Operation string }

func (e *NotImplementedError) Error() string { return ErrNotImplemented.Error() + ": " + e.Operation }

// Is делает ошибку распознаваемой через errors.Is(err, ErrNotImplemented).
func (e *NotImplementedError) Is(target error) bool { return target == ErrNotImplemented }

func notImplemented(operation string) error {
	return apperr.Wrap(apperr.NotFound, &NotImplementedError{Operation: operation})
}
