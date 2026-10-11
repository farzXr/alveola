package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const plain = "s3cr3t-value"

// holder — структура с секретом, как раздел конфигурации.
type holder struct {
	DSN  Secret `json:"dsn"`
	Addr string `json:"addr"`
}

// Секрет маскируется во всех способах вывода, через которые он
// попадает в журнал (13a-technology-stack.md, раздел 3.4, правило 3).
func TestSecret_MaskedInEveryOutput(t *testing.T) {
	t.Parallel()
	s := Secret(plain)
	h := holder{DSN: s, Addr: ":5432"}
	// Глагол, неприменимый к строке: fmt печатает значение в
	// диагностике %!d(...). Формат в переменной — иначе go vet
	// отвергает вызов ещё до запуска теста.
	badVerb := "%d"

	outputs := map[string]string{
		"%v":             fmt.Sprintf("%v", s),
		"%s":             fmt.Sprintf("%s", s),
		"%q":             fmt.Sprintf("%q", s),
		"%x":             fmt.Sprintf("%x", s),
		"%X":             fmt.Sprintf("%X", s),
		"%#v":            fmt.Sprintf("%#v", s),
		"%d (ошибочный)": fmt.Sprintf(badVerb, s),
		"struct %v":      fmt.Sprintf("%v", h),
		"struct %+v":     fmt.Sprintf("%+v", h),
		"struct %#v":     fmt.Sprintf("%#v", h),
		"pointer %+v":    fmt.Sprintf("%+v", &h),
		"Sprint":         fmt.Sprint(s),
		"Errorf %w":      fmt.Errorf("подключение: %v", s).Error(),
		"errors.Join":    errors.Join(fmt.Errorf("%s", s)).Error(),
	}

	js, err := json.Marshal(h)
	require.NoError(t, err)
	outputs["json.Marshal"] = string(js)

	var jsonLog, textLog bytes.Buffer
	slog.New(slog.NewJSONHandler(&jsonLog, nil)).Info("старт",
		"dsn", s, "cfg", h, slog.Group("pg", "dsn", s))
	slog.New(slog.NewTextHandler(&textLog, nil)).Info("старт",
		"dsn", s, "cfg", h, slog.Group("pg", "dsn", s))
	outputs["slog JSON"] = jsonLog.String()
	outputs["slog text"] = textLog.String()

	for name, out := range outputs {
		assert.NotContains(t, out, plain, "%s: значение секрета в выводе: %s", name, out)
		assert.Contains(t, out, redacted, "%s: маска отсутствует: %s", name, out)
	}
}

func TestSecret_Reveal(t *testing.T) {
	t.Parallel()
	assert.Equal(t, plain, Secret(plain).Reveal())
}
