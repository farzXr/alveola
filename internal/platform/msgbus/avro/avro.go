// Package avro — Avro-схемы топиков и кодек тела события для шины Kafka
// (R2.2.3).
//
// Схемы — gen/avro (порождаются из 06-data-contracts.md, раздел 3,
// скриптом scripts/gen-avro.py): каталог сопоставляет топику его схему и
// тему реестра «<топик>-value» (стратегия имени по топику, как у
// сериализаторов Confluent и Apicurio).
//
// Модули публикуют и получают тело события в JSON с полями Avro-схемы
// (00-conventions.md, раздел 11.1): кодек переводит этот JSON в двоичный
// Avro при записи в Kafka и обратно при чтении, поэтому объявления портов и
// типы событий от кодирования не зависят. Кодек свой, а не обобщённый
// режим hamba/avro: тот требует time.Time для timestamp-millis, ключ
// варианта объединения по имени типа и float32 для float, а тело события —
// JSON с числом миллисекунд и объединением без обёртки. hamba/avro
// используется для разбора схем (дерево типов, отпечаток); совместимость
// версий проверяет реестр (FULL_TRANSITIVE).
//
// Чтение — по схеме записавшего (её даёт реестр по schema_id) с
// проекцией на схему читателя (06, раздел 6.1): поле, которого не было у
// записавшего, получает значение по умолчанию; поле, неизвестное читателю,
// отбрасывается; неизвестный читателю символ перечисления заменяется его
// default (UNKNOWN).
package avro

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/hamba/avro/v2"

	genavro "alveola/gen/avro"
)

// Schema — разобранная схема: текст (как он зарегистрирован в реестре) и
// дерево hamba/avro.
type Schema struct {
	text   string
	schema *avro.RecordSchema
}

// Parse разбирает текст Avro-схемы (схема записавшего из реестра, схема
// каталога). Схема — запись (record): тело события — объект JSON.
func Parse(text string) (*Schema, error) {
	// Свой кэш имён на каждую схему: версии одной схемы (записавшего и
	// читателя) объявляют одни и те же имена, общий кэш hamba/avro
	// подставил бы в ссылку определение из другой версии.
	s, err := avro.ParseWithCache(text, "", &avro.SchemaCache{})
	if err != nil {
		return nil, fmt.Errorf("avro: разбор схемы: %w", err)
	}
	rec, ok := s.(*avro.RecordSchema)
	if !ok {
		return nil, fmt.Errorf("avro: схема тела события — %s, а не record", s.Type())
	}
	return &Schema{text: text, schema: rec}, nil
}

// Text — текст схемы.
func (s *Schema) Text() string { return s.text }

// Name — полное имя записи (пространство имён и имя).
func (s *Schema) Name() string { return s.schema.FullName() }

// Fingerprint — отпечаток канонической формы (SHA-256): одинаков у схем,
// различающихся только оформлением.
func (s *Schema) Fingerprint() [32]byte { return s.schema.Fingerprint() }

// Hamba — дерево схемы hamba/avro (проверка совместимости в тестах и
// в шаге 5 конвейера).
func (s *Schema) Hamba() avro.Schema { return s.schema }

// Subject — тема реестра схем для тела событий топика.
func Subject(topic string) string { return topic + "-value" }

// Catalog — схемы топиков, встроенные в бинарь.
type Catalog struct {
	byTopic map[string]*Schema
}

// Load читает каталог из файлов <топик>.avsc файловой системы fsys.
func Load(fsys fs.FS) (*Catalog, error) {
	names, err := fs.Glob(fsys, "*.avsc")
	if err != nil {
		return nil, fmt.Errorf("avro: каталог схем: %w", err)
	}
	if len(names) == 0 {
		return nil, errors.New("avro: каталог схем пуст")
	}
	c := &Catalog{byTopic: make(map[string]*Schema, len(names))}
	for _, name := range names {
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("avro: %s: %w", name, err)
		}
		s, err := Parse(string(b))
		if err != nil {
			return nil, fmt.Errorf("avro: %s: %w", name, err)
		}
		c.byTopic[strings.TrimSuffix(path.Base(name), ".avsc")] = s
	}
	return c, nil
}

// Embedded — каталог схем gen/avro, встроенный в бинарь.
func Embedded() (*Catalog, error) { return Load(genavro.FS) }

// Schema — схема тела событий топика.
func (c *Catalog) Schema(topic string) (*Schema, bool) {
	s, ok := c.byTopic[topic]
	return s, ok
}

// Topics — топики каталога по алфавиту.
func (c *Catalog) Topics() []string {
	out := make([]string, 0, len(c.byTopic))
	for t := range c.byTopic {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// CheckRules — правила 06-data-contracts.md, раздел 6.1, которые не
// проверяет режим совместимости реестра: у каждого перечисления задан
// default, и первый символ — UNKNOWN (без default добавление символа
// ломает потребителей, собранных со старой схемой); элементы массива или map
// занимают байты: на этом держится предел разбора тела (blockCount) и
// принятие риска по hamba/avro/v2 в osv-scanner.toml.
func CheckRules(s *Schema) []error {
	var errs []error
	seen := map[string]bool{}
	var walk func(t avro.Schema)
	walk = func(t avro.Schema) {
		switch v := t.(type) {
		case *avro.RefSchema:
			walk(v.Schema())
		case *avro.RecordSchema:
			if seen[v.FullName()] {
				return
			}
			seen[v.FullName()] = true
			for _, f := range v.Fields() {
				walk(f.Type())
			}
		case *avro.EnumSchema:
			if seen[v.FullName()] {
				return
			}
			seen[v.FullName()] = true
			if v.Default() == "" {
				errs = append(errs, fmt.Errorf("перечисление %s: нет default", v.FullName()))
			}
			if syms := v.Symbols(); len(syms) == 0 || syms[0] != "UNKNOWN" {
				errs = append(errs, fmt.Errorf("перечисление %s: первый символ не UNKNOWN", v.FullName()))
			}
		case *avro.UnionSchema:
			for _, u := range v.Types() {
				walk(u)
			}
		case *avro.ArraySchema:
			if zeroSize(v.Items(), map[string]bool{}) {
				errs = append(errs, fmt.Errorf("массив с элементами нулевого размера: %s", v.String()))
			}
			walk(v.Items())
		case *avro.MapSchema:
			if zeroSize(v.Values(), map[string]bool{}) {
				errs = append(errs, fmt.Errorf("map с элементами нулевого размера: %s", v.String()))
			}
			walk(v.Values())
		}
	}
	walk(s.schema)
	return errs
}

// zeroSize — значение типа кодируется нулём байтов: null, fixed размера 0 и
// запись только из таких полей. Объединение занимает хотя бы индекс ветви.
func zeroSize(t avro.Schema, seen map[string]bool) bool {
	switch v := t.(type) {
	case *avro.RefSchema:
		return zeroSize(v.Schema(), seen)
	case *avro.FixedSchema:
		return v.Size() == 0
	case *avro.RecordSchema:
		if seen[v.FullName()] {
			return false
		}
		seen[v.FullName()] = true
		for _, f := range v.Fields() {
			if !zeroSize(f.Type(), seen) {
				return false
			}
		}
		return true
	}
	return t.Type() == avro.Null
}
