//go:build schema

// Package schema — шаг 5 конвейера CI «Schema check»
// (11-cicd-and-environments.md, раздел 2): совместимость Avro-схем топиков
// в режиме FULL_TRANSITIVE (06-data-contracts.md, раздел 6.1). Запуск —
// make schema-check (нужен Docker и полная история git).
//
// Реестр — Apicurio Registry в контейнере (testkit.Apicurio) с правилами
// кластера, а не реестр staging: тот внутри кластера без внешнего доступа,
// а его содержимое — те же версии, что в истории ветки main (их
// регистрирует задача миграций каждого выката). Каждая версия каждого
// файла gen/avro/<топик>.avsc из истории git регистрируется по порядку
// коммитов, затем версия рабочего дерева: реестр сверяет её со ВСЕМИ
// прежними версиями темы — это и есть FULL_TRANSITIVE, а не сравнение с
// версией базовой ветки.
//
// Схемы gen/avro порождаются из 06 (make gen; совпадение проверяет
// make gen-check, шаг 4), поэтому история файла — история схемы
// контракта.
package schema

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/msgbus/avro"
	"alveola/internal/platform/schemareg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// repoRoot — корень репозитория (тест выполняется в test/schema).
var repoRoot = filepath.Join("..", "..")

func git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", repoRoot}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, "git %v: %s", args, stderr.String())
	return string(out)
}

// TestSchemas_FullTransitiveAgainstHistory — шаг 5: каждая схема
// рабочего дерева совместима со всеми своими версиями из истории и
// соблюдает правила 06, раздел 6.1.
func TestSchemas_FullTransitiveAgainstHistory(t *testing.T) {
	require.Equal(t, "false", strings.TrimSpace(git(t, "rev-parse", "--is-shallow-repository")),
		"история git неполна: нужен checkout с fetch-depth: 0, иначе прежние версии схем не видны")
	catalog, err := avro.Embedded()
	require.NoError(t, err)
	reg := testkit.Apicurio(t).Client(t)
	mode, err := reg.Compatibility(t.Context())
	require.NoError(t, err)
	require.Equal(t, schemareg.FullTransitive, mode, "реестр проверки — с правилом кластера")

	// Темы — с уникальным префиксом: реестр пакета общий с тестом ниже.
	prefix := "ci-" + uuid.NewString()[:8] + "."
	for _, topic := range catalog.Topics() {
		t.Run(topic, func(t *testing.T) {
			current, _ := catalog.Schema(topic)
			for _, e := range avro.CheckRules(current) {
				t.Errorf("правило 06, раздел 6.1: %v", e)
			}
			file := path.Join("gen/avro", topic+".avsc")
			subject := avro.Subject(prefix + topic)
			revs := strings.Fields(git(t, "log", "--reverse", "--format=%H", "--", file))
			for _, rev := range revs {
				text := git(t, "show", rev+":"+file)
				_, err := reg.Register(t.Context(), subject, text)
				require.NoError(t, err, "версия %s из %.12s уже прошла проверку при слиянии", file, rev)
			}
			_, err := reg.Register(t.Context(), subject, current.Text())
			if errors.Is(err, schemareg.ErrIncompatible) {
				t.Fatalf("схема топика %s несовместима с версиями истории (%d) в режиме FULL_TRANSITIVE: %v\n"+
					"Совместимы только добавление поля с default и символа перечисления (06, раздел 6.1); "+
					"несовместимое изменение — новый топик %s с увеличенной версией.",
					topic, len(revs), err, topic)
			}
			require.NoError(t, err)
		})
	}
}

// TestRegistry_RejectsIncompatible — проверка самой проверки: реестр шага
// отвергает схему, совместимую с последней версией, но не с первой
// (BACKWARD и FULL её приняли бы), и смену типа поля. Без этого
// ошибочная настройка реестра (правило не применилось) открыла бы шаг
// молча.
func TestRegistry_RejectsIncompatible(t *testing.T) {
	reg := testkit.Apicurio(t).Client(t)
	subject := "ci-self-" + uuid.NewString() + "-value"
	for _, text := range []string{
		`{"type":"record","name":"T","namespace":"t","fields":[{"name":"a","type":"string"}]}`,
		`{"type":"record","name":"T","namespace":"t","fields":[{"name":"a","type":"string","default":"x"}]}`,
	} {
		_, err := reg.Register(t.Context(), subject, text)
		require.NoError(t, err)
	}
	_, err := reg.Register(t.Context(), subject, `{"type":"record","name":"T","namespace":"t","fields":[]}`)
	assert.ErrorIs(t, err, schemareg.ErrIncompatible, "транзитивная несовместимость")
	_, err = reg.Register(t.Context(), subject,
		`{"type":"record","name":"T","namespace":"t","fields":[{"name":"a","type":"long","default":1}]}`)
	assert.ErrorIs(t, err, schemareg.ErrIncompatible, "смена типа")
}
