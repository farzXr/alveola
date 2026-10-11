package httpin

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	aggregationport "alveola/internal/telemetry/aggregation/port"
)

// contractPath — контракт относительно каталога пакета: go test запускает
// тест в каталоге пакета.
const contractPath = "../../../../docs/phases/phase-b-requirements-and-contracts/api/alveola-api.yaml"

// Верхняя граница deviceLimit в контракте — тот же предел, что у ответа
// текущих показаний: разойдись они, расширение FR-45 снова позволяло бы
// организацию, которую дашборд показывает не целиком (R0.6.7).
func TestLimitOverrideDeviceLimit_MatchesContract(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.FromSlash(contractPath))
	require.NoError(t, err)
	m := regexp.MustCompile(`(?m)^    CustomLimitOverride:\n(?:      .*\n)*?        deviceLimit:\n(?:          .*\n)*?          maximum: (\d+)$`).FindSubmatch(raw)
	require.NotNil(t, m, "у deviceLimit схемы CustomLimitOverride нет maximum")
	limit, err := strconv.Atoi(string(m[1]))
	require.NoError(t, err)
	assert.Equal(t, aggregationport.MaxLatestDevices, limit)
}

// reasonPattern — pattern схемы SupportReason из контракта в синтаксисе
// RE2. Запись ECMA-262 контракта совпадает с RE2 во всём, кроме \uXXXX —
// он переводится в \x{XXXX}; $ без флага m в обоих — конец строки.
func reasonPattern(t *testing.T) *regexp.Regexp {
	t.Helper()
	raw, err := os.ReadFile(filepath.FromSlash(contractPath))
	require.NoError(t, err)
	m := regexp.MustCompile(`(?m)^    SupportReason:\n(?:      .*\n)*?      pattern: '([^']+)'$`).FindSubmatch(raw)
	require.NotNil(t, m, "в контракте нет pattern схемы SupportReason")
	re2 := regexp.MustCompile(`\\u([0-9a-fA-F]{4})`).ReplaceAllString(string(m[1]), `\x{$1}`)
	return regexp.MustCompile(re2)
}

// accepts — основание принято reasonOf; принятое возвращается без
// изменений, отказ — 422 /reason.
func accepts(t *testing.T, reason string) bool {
	t.Helper()
	got, err := reasonOf(true, reason)
	if err != nil {
		require.Equal(t, apperr.Invalid, apperr.KindOf(err), "%q", reason)
		v := apperr.ViolationsOf(err)
		require.Len(t, v, 1)
		assert.Equal(t, "/reason", v[0].Pointer)
		return false
	}
	assert.Equal(t, reason, got, "основание не обрезается")
	return true
}

// Основание консоли принимается сервером тогда и только тогда, когда оно
// допустимо по схеме SupportReason контракта (minLength 10 и pattern).
// Иначе Schemathesis находит расхождение: допустимое по контракту
// основание, отвергнутое сервером (проход positive), или недопустимое,
// принятое сервером (negative). Так было с «9 символов и перевод строки»:
// сервер обрезал пробелы до проверки длины.
func TestReasonOf_MatchesContract(t *testing.T) {
	t.Parallel()
	re := reasonPattern(t)
	agree := func(reason string) {
		t.Helper()
		ok := accepts(t, reason)
		assert.Equal(t, re.MatchString(reason) && utf8.RuneCountInString(reason) >= minReasonLength, ok, "%q", reason)
	}
	for _, c := range []struct {
		reason string
		ok     bool
	}{
		{"нарушение условий", true},
		{"0123456789", true},
		{"012345678", false},
		{"абвгдеёжзи", true},   // 10 символов, 20 байт: длина — в символах
		{"абвгдеёжз", false},   // 9 символов, 18 байт
		{"😀😀😀😀😀😀😀😀😀😀", true},   // символы вне BMP — по одному
		{"a        b", true},   // пробелы внутри допустимы
		{"123456789\n", false}, // найдено Schemathesis: 10 символов с переводом строки
		{" 0123456789", false},
		{"0123456789 ", false},
		{"\t0123456789", false},
		{"0123456789\r\n", false},
		{"\u00a00123456789", false}, // неразрывный пробел
		{"0123456789\u0085", false}, // NEL
		{"0123456789\u3000", false}, // идеографический пробел
		{"\u20280123456789", false}, // разделитель строк
		{"\x1c0123456789", true},    // не White_Space (Python \s его включает)
		{"\ufeff0123456789", true},  // BOM — не White_Space (ECMA \s его включает)
		{"\u200b0123456789", true},  // пробел нулевой ширины — не White_Space
		{strings.Repeat(" ", 12), false},
	} {
		assert.Equal(t, c.ok, accepts(t, c.reason), "%q", c.reason)
		agree(c.reason)
	}
	// Каждый символ первых двух плоскостей Unicode (все символы
	// White_Space — до U+3000) в начале и в конце основания.
	for r := rune(0); r <= 0x1ffff; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		agree(string(r) + "abcdefghi")
		agree("abcdefghi" + string(r))
	}
}

// Без тела — 400, а не 422: основания нет вовсе.
func TestReasonOf_NoBody(t *testing.T) {
	t.Parallel()
	_, err := reasonOf(false, "")
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err))
}
