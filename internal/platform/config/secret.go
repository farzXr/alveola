package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
)

// redacted — то, что выводится вместо значения секрета.
const redacted = "[REDACTED]"

// Secret — строка, которую нельзя случайно вывести (13a-technology-stack.md,
// раздел 3.4, правило 3).
//
// Переопределения String() недостаточно: log/slog при выводе значения
// обращается к LogValuer, %#v — к GoStringer, json.Marshal — к
// json.Marshaler. Поэтому тип реализует все четыре интерфейса, а
// значение отдаёт только Reveal(): его вызовы перечислимы поиском по
// коду (`grep -rn '\.Reveal()'`), и каждый виден на ревью.
//
// Пятый интерфейс, fmt.Formatter, добавлен сверх 13a: глагол,
// неприменимый к строке (%d, %t), fmt обрабатывает без String() и
// печатает значение отражением — «%!d(config.Secret=пароль)». Format
// перехватывает все глаголы.
type Secret string

// String маскирует значение для fmt (%v, %s, %q, %x) и для всего, что
// вызывает fmt.Stringer.
func (s Secret) String() string { return redacted }

// GoString маскирует значение для %#v: без него fmt выводит строковое
// значение как есть, минуя String().
func (s Secret) GoString() string { return `"` + redacted + `"` }

// Format маскирует значение для любого глагола fmt, включая ошибочные.
func (s Secret) Format(f fmt.State, verb rune) {
	out := redacted
	switch {
	case verb == 'v' && f.Flag('#'):
		out = s.GoString()
	case verb == 'q':
		out = strconv.Quote(redacted)
	}
	// Ошибку записи в fmt.State вернуть некуда: интерфейс Formatter её
	// не предусматривает, fmt сам учитывает ошибки своего буфера.
	fmt.Fprint(f, out) //nolint:errcheck // см. комментарий выше
}

// LogValue маскирует значение для log/slog, в том числе внутри групп и
// при выводе структуры конфигурации целиком.
func (s Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalJSON маскирует значение при сериализации в JSON — например, в
// диагностическом выводе конфигурации.
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// Reveal возвращает настоящее значение. Вызывается только там, где
// значение передаётся библиотеке-потребителю (DSN драйверу, ключ
// шифрования), и никогда — в журнал.
func (s Secret) Reveal() string { return string(s) }

// Проверка на этапе компиляции: тип реализует все пять интерфейсов.
var (
	_ fmt.Formatter  = Secret("")
	_ fmt.Stringer   = Secret("")
	_ fmt.GoStringer = Secret("")
	_ slog.LogValuer = Secret("")
	_ json.Marshaler = Secret("")
)
