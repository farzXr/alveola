package avro

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/hamba/avro/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Каталог gen/avro: схемы всех топиков с подразделом в 06, и каждая
// соблюдает правила 06, раздел 6.1.
func TestEmbedded_CatalogAndRules(t *testing.T) {
	t.Parallel()
	c, err := Embedded()
	require.NoError(t, err)
	var events, queues []string
	for _, topic := range c.Topics() {
		if strings.Contains(topic, ".dlq.") {
			queues = append(queues, topic)
		} else {
			events = append(events, topic)
		}
	}
	assert.Equal(t, []string{
		"activity.recorded.v1", "alerts.events.v1", "device.binding.changed.v1", "device.certificate.revoked.v1",
		"device.command.changed.v1", "device.heartbeat.v1", "device.presence.v1",
		"device.status.changed.v1", "notifications.requested.v1", "rules.changed.v1", "telemetry.raw.v1",
		"telemetry.validated.v1", "tenant.data-request.created.v1", "tenant.member.changed.v1",
		"tenant.status.changed.v1", "usage.threshold.reached.v1",
	}, events)
	assert.Len(t, queues, 16, "очереди неразобранных: таблица 06-data-contracts.md, раздел 3.8")
	for _, topic := range c.Topics() {
		s, _ := c.Schema(topic)
		assert.Empty(t, CheckRules(s), topic)
	}
	_, ok := c.Schema("site.lifecycle.changed.v1")
	assert.False(t, ok, "у топика без подраздела схемы в 06 схемы нет")
	assert.Equal(t, "alerts.events.v1-value", Subject("alerts.events.v1"))
}

func TestCheckRules_Violations(t *testing.T) {
	t.Parallel()
	s := mustParse(t, `{"type":"record","name":"R","namespace":"t","fields":[
	  {"name":"a","type":{"type":"enum","name":"NoDefault","symbols":["UNKNOWN","A"]}},
	  {"name":"b","type":{"type":"enum","name":"NotFirst","symbols":["A","UNKNOWN"],"default":"UNKNOWN"}}]}`)
	errs := CheckRules(s)
	require.Len(t, errs, 2)
	assert.Contains(t, errs[0].Error()+errs[1].Error(), "t.NoDefault: нет default")
	assert.Contains(t, errs[0].Error()+errs[1].Error(), "t.NotFirst: первый символ не UNKNOWN")
}

// Каждая схема каталога: тело, порождённое по схеме (необязательные поля —
// null и заполненные, каждый вариант объединения записей), проходит
// запись в Avro и чтение без изменений.
func TestCodec_RoundTripEverySchema(t *testing.T) {
	t.Parallel()
	c, err := Embedded()
	require.NoError(t, err)
	for _, topic := range c.Topics() {
		s, _ := c.Schema(topic)
		for i, sample := range samples(s.Hamba()) {
			t.Run(fmt.Sprintf("%s/%d", topic, i), func(t *testing.T) {
				in, err := json.Marshal(sample)
				require.NoError(t, err)
				bin, err := s.Encode(in)
				require.NoError(t, err)
				out, err := Decode(s, s, bin)
				require.NoError(t, err)
				assert.JSONEq(t, string(in), string(out))
			})
		}
	}
}

func TestCodec_Values(t *testing.T) {
	t.Parallel()
	s := mustParse(t, `{"type":"record","name":"R","namespace":"t","fields":[
	  {"name":"f","type":"float"},
	  {"name":"d","type":"double"},
	  {"name":"ts","type":{"type":"long","logicalType":"timestamp-millis"}},
	  {"name":"opt","type":["null",{"type":"long","logicalType":"timestamp-millis"}],"default":null},
	  {"name":"b","type":"bytes"},
	  {"name":"m","type":{"type":"map","values":"string"}},
	  {"name":"arr","type":{"type":"array","items":"int"}},
	  {"name":"flag","type":"boolean","default":false}]}`)
	in := `{"f":22.1,"d":0.1,"ts":1761400000123,"opt":1761400000999,"b":"AQI=","m":{"k":"v","a":"b"},"arr":[1,-2,3]}`
	bin, err := s.Encode([]byte(in))
	require.NoError(t, err)
	out, err := Decode(s, s, bin)
	require.NoError(t, err)
	// float32 — кратчайшая запись: 22.1, а не 22.100000381469727;
	// отсутствовавшее поле — умолчание схемы.
	assert.JSONEq(t, `{"f":22.1,"d":0.1,"ts":1761400000123,"opt":1761400000999,"b":"AQI=","m":{"k":"v","a":"b"},"arr":[1,-2,3],"flag":false}`, string(out))
}

// Необязательное поле: null и значение без обёртки; null в обязательном
// поле — ошибка.
func TestCodec_Nullable(t *testing.T) {
	t.Parallel()
	s := mustParse(t, `{"type":"record","name":"R","namespace":"t","fields":[
	  {"name":"site_id","type":["null","string"],"default":null},
	  {"name":"id","type":"string"}]}`)
	for _, in := range []string{`{"site_id":null,"id":"a"}`, `{"site_id":"s","id":"a"}`} {
		bin, err := s.Encode([]byte(in))
		require.NoError(t, err, in)
		out, err := Decode(s, s, bin)
		require.NoError(t, err)
		assert.JSONEq(t, in, string(out))
	}
	bin, err := s.Encode([]byte(`{"id":"a"}`))
	require.NoError(t, err)
	assert.Equal(t, []byte{0, 2, 'a'}, bin, "отсутствующее поле — умолчание null (ветвь 0)")
	_, err = s.Encode([]byte(`{"site_id":null,"id":null}`))
	require.ErrorContains(t, err, "R.id: ожидалась строка")
}

func TestCodec_EncodeRejectsContractMismatch(t *testing.T) {
	t.Parallel()
	s := mustParse(t, `{"type":"record","name":"R","namespace":"t","fields":[
	  {"name":"id","type":"string"},
	  {"name":"n","type":"int"},
	  {"name":"kind","type":{"type":"enum","name":"K","symbols":["UNKNOWN","A"],"default":"UNKNOWN"}},
	  {"name":"p","type":[{"type":"record","name":"X","fields":[{"name":"x","type":"string","default":""}]},
	                      {"type":"record","name":"Y","fields":[{"name":"y","type":"string","default":""}]}]}]}`)
	cases := []struct{ name, body, want string }{
		{"поле вне схемы", `{"id":"a","n":1,"kind":"A","p":{"x":"q"},"extra":1}`, "R.extra: поля нет в схеме"},
		{"нет обязательного поля", `{"n":1,"kind":"A","p":{"x":"q"}}`, "R.id: поле обязательно"},
		{"символ вне перечисления", `{"id":"a","n":1,"kind":"B","p":{"x":"q"}}`, `"B" — не символ перечисления t.K`},
		{"int вне диапазона", `{"id":"a","n":3000000000,"kind":"A","p":{"x":"q"}}`, "не int"},
		{"неоднозначный вариант", `{"id":"a","n":1,"kind":"A","p":{}}`, "нескольким вариантам"},
		{"тип поля", `{"id":1,"n":1,"kind":"A","p":{"x":"q"}}`, "R.id: ожидалась строка"},
		{"не JSON", `{`, "тело не JSON"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Encode([]byte(tc.body))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// Чтение по схеме записавшего с проекцией на схему читателя (06,
// раздел 6.1): новое поле записавшего отбрасывается, новый символ —
// default читателя (UNKNOWN), поле, которого нет у записавшего, — умолчание
// читателя; вариант объединения — по имени ветви записавшего, даже когда
// состав полей подошёл бы другой ветви.
func TestCodec_ProjectionOnReader(t *testing.T) {
	t.Parallel()
	v1 := mustParse(t, `{"type":"record","name":"E","namespace":"t","fields":[
	  {"name":"id","type":"string"},
	  {"name":"kind","type":{"type":"enum","name":"K","symbols":["UNKNOWN","A"],"default":"UNKNOWN"}},
	  {"name":"p","type":[{"type":"record","name":"X","fields":[{"name":"x","type":"string"}]},
	                      {"type":"record","name":"Y","fields":[{"name":"y","type":"string"}]}]}]}`)
	v2 := mustParse(t, `{"type":"record","name":"E","namespace":"t","fields":[
	  {"name":"id","type":"string"},
	  {"name":"kind","type":{"type":"enum","name":"K","symbols":["UNKNOWN","A","B"],"default":"UNKNOWN"}},
	  {"name":"p","type":[{"type":"record","name":"X","fields":[{"name":"x","type":"string"}]},
	                      {"type":"record","name":"Y","fields":[{"name":"y","type":"string"}]}]},
	  {"name":"note","type":["null","string"],"default":null},
	  {"name":"count","type":"int","default":7}]}`)

	newer, err := v2.Encode([]byte(`{"id":"a","kind":"B","p":{"y":"y"},"note":"n","count":1}`))
	require.NoError(t, err)
	out, unknown, err := DecodeReporting(v2, v1, newer)
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"a","kind":"UNKNOWN","p":{"y":"y"}}`, string(out))
	assert.Equal(t, []string{"t.K"}, unknown, "замена символа умолчанием не молчалива")

	older, err := v1.Encode([]byte(`{"id":"a","kind":"A","p":{"x":"x"}}`))
	require.NoError(t, err)
	out, unknown, err = DecodeReporting(v1, v2, older)
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"a","kind":"A","p":{"x":"x"},"note":null,"count":7}`, string(out))
	assert.Empty(t, unknown)

	// Ветвь Y: состав полей записавшего совпадает у X и Y, выбирает имя
	// ветви. У читателя ветви различаются полями по умолчанию.
	y := rawBody(func(w *rawWriter) {
		w.str("a")
		w.long(1) // kind = A
		w.long(1) // ветвь Y
		w.str("y")
	})
	same := mustParse(t, `{"type":"record","name":"E","namespace":"t","fields":[
	  {"name":"id","type":"string"},
	  {"name":"kind","type":{"type":"enum","name":"K","symbols":["UNKNOWN","A"],"default":"UNKNOWN"}},
	  {"name":"p","type":[{"type":"record","name":"X","fields":[{"name":"v","type":"string","default":""}]},
	                      {"type":"record","name":"Y","fields":[{"name":"v","type":"string","default":""}]}]}]}`)
	reader := mustParse(t, `{"type":"record","name":"E","namespace":"t","fields":[
	  {"name":"id","type":"string"},
	  {"name":"kind","type":{"type":"enum","name":"K","symbols":["UNKNOWN","A"],"default":"UNKNOWN"}},
	  {"name":"p","type":[{"type":"record","name":"X","fields":[{"name":"v","type":"string","default":""},{"name":"only_x","type":"string","default":"xx"}]},
	                      {"type":"record","name":"Y","fields":[{"name":"v","type":"string","default":""},{"name":"only_y","type":"string","default":"yy"}]}]}]}`)
	out, err = Decode(same, reader, y)
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"a","kind":"A","p":{"v":"y","only_y":"yy"}}`, string(out))
}

func TestCodec_DecodeRejectsGarbage(t *testing.T) {
	t.Parallel()
	s := mustParse(t, `{"type":"record","name":"R","namespace":"t","fields":[{"name":"s","type":"string"}]}`)
	_, err := Decode(s, s, []byte{0x10, 'a'})
	require.Error(t, err, "оборванная строка")
	bin, err := s.Encode([]byte(`{"s":"a"}`))
	require.NoError(t, err)
	_, err = Decode(s, s, append(bin, 0))
	require.ErrorContains(t, err, "лишние 1 байт")
}

func TestFrame(t *testing.T) {
	t.Parallel()
	b := Frame(258, []byte{9, 8})
	assert.Equal(t, []byte{0, 0, 0, 1, 2, 9, 8}, b)
	id, body, ok := Unframe(b)
	require.True(t, ok)
	assert.Equal(t, int32(258), id)
	assert.Equal(t, []byte{9, 8}, body)
	_, _, ok = Unframe([]byte(`{"a":1}`))
	assert.False(t, ok, "JSON — не формат Confluent")
	_, _, ok = Unframe([]byte{0, 1})
	assert.False(t, ok, "короче префикса")
}

func mustParse(t *testing.T, text string) *Schema {
	t.Helper()
	s, err := Parse(text)
	require.NoError(t, err)
	return s
}

type rawWriter struct{ b []byte }

func (w *rawWriter) long(v int64) {
	u := uint64(v<<1) ^ uint64(v>>63) // #nosec G115 -- zigzag теста
	for u >= 0x80 {
		w.b = append(w.b, byte(u)|0x80)
		u >>= 7
	}
	w.b = append(w.b, byte(u))
}

func (w *rawWriter) str(s string) { w.long(int64(len(s))); w.b = append(w.b, s...) }

func rawBody(f func(*rawWriter)) []byte {
	w := &rawWriter{}
	f(w)
	return w.b
}

// samples — тела по схеме: все необязательные поля null; все заполнены;
// по одному телу на каждый вариант объединения записей.
func samples(t avro.Schema) []any {
	out := []any{sample(t, false, 0), sample(t, true, 0)}
	for i := 1; i < maxUnionBranches(t, map[string]bool{}); i++ {
		out = append(out, sample(t, true, i))
	}
	return out
}

func maxUnionBranches(t avro.Schema, seen map[string]bool) int {
	n := 1
	switch s := deref(t).(type) {
	case *avro.RecordSchema:
		if seen[s.FullName()] {
			return 1
		}
		seen[s.FullName()] = true
		for _, f := range s.Fields() {
			n = max(n, maxUnionBranches(f.Type(), seen))
		}
	case *avro.UnionSchema:
		recs := 0
		for _, u := range s.Types() {
			if _, ok := deref(u).(*avro.RecordSchema); ok {
				recs++
			}
			n = max(n, maxUnionBranches(u, seen))
		}
		n = max(n, recs)
	case *avro.ArraySchema:
		n = maxUnionBranches(s.Items(), seen)
	case *avro.MapSchema:
		n = maxUnionBranches(s.Values(), seen)
	}
	return n
}

func sample(t avro.Schema, filled bool, variant int) any {
	switch s := deref(t).(type) {
	case *avro.PrimitiveSchema:
		switch s.Type() {
		case avro.Boolean:
			return filled
		case avro.Int:
			return 42
		case avro.Long:
			return int64(1761400000123)
		case avro.Float:
			return 22.1
		case avro.Double:
			return 0.25
		case avro.String:
			return "s"
		case avro.Bytes:
			return "AQI="
		case avro.Null, avro.Record, avro.Error, avro.Ref, avro.Enum, avro.Array, avro.Map, avro.Union, avro.Fixed:
			return nil
		}
		return nil
	case *avro.EnumSchema:
		syms := s.Symbols()
		return syms[len(syms)-1]
	case *avro.RecordSchema:
		obj := map[string]any{}
		for _, f := range s.Fields() {
			obj[f.Name()] = sample(f.Type(), filled, variant)
		}
		return obj
	case *avro.UnionSchema:
		var recs []avro.Schema
		var other avro.Schema
		hasNull := false
		for _, u := range s.Types() {
			switch d := deref(u).(type) {
			case *avro.RecordSchema:
				recs = append(recs, d)
			case *avro.NullSchema:
				hasNull = true
			default:
				other = d
			}
		}
		if hasNull && !filled {
			return nil
		}
		if len(recs) > 0 {
			return sample(recs[variant%len(recs)], filled, variant)
		}
		return sample(other, filled, variant)
	case *avro.ArraySchema:
		return []any{sample(s.Items(), filled, variant)}
	case *avro.MapSchema:
		return map[string]any{"k": sample(s.Values(), filled, variant)}
	}
	return nil
}

// nil-срез и nil-map Go (null в JSON) — пустые массив и map.
func TestCodec_NullCollectionsAreEmpty(t *testing.T) {
	t.Parallel()
	s := mustParse(t, `{"type":"record","name":"R","namespace":"t","fields":[
	  {"name":"m","type":{"type":"map","values":"string"}},
	  {"name":"a","type":{"type":"array","items":"string"}}]}`)
	bin, err := s.Encode([]byte(`{"m":null,"a":null}`))
	require.NoError(t, err)
	out, err := Decode(s, s, bin)
	require.NoError(t, err)
	assert.JSONEq(t, `{"m":{},"a":[]}`, string(out))
}

// Принятие риска по hamba/avro/v2 (osv-scanner.toml) держится на этой посылке:
// элемент контейнера в каталоге занимает байты.
func TestEmbedded_NoZeroSizeElements(t *testing.T) {
	t.Parallel()
	c, err := Embedded()
	require.NoError(t, err)
	require.NotEmpty(t, c.Topics())
	for _, topic := range c.Topics() {
		s, _ := c.Schema(topic)
		for _, e := range CheckRules(s) {
			assert.NotContains(t, e.Error(), "нулевого размера", topic)
		}
	}
}

func TestCheckRules_ZeroSizeElements(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"null":         `{"type":"array","items":"null"}`,
		"map":          `{"type":"map","values":"null"}`,
		"fixed":        `{"type":"array","items":{"type":"fixed","name":"F","size":0}}`,
		"record":       `{"type":"array","items":{"type":"record","name":"R","fields":[{"name":"a","type":"null"}]}}`,
		"empty record": `{"type":"array","items":{"type":"record","name":"E","fields":[]}}`,
	}
	for name, typ := range cases {
		s := mustParse(t, `{"type":"record","name":"A","fields":[{"name":"xs","type":`+typ+`}]}`)
		assert.Len(t, CheckRules(s), 1, name)
	}
	for name, typ := range map[string]string{
		"long":  `{"type":"array","items":"long"}`,
		"union": `{"type":"array","items":["null","long"]}`,
	} {
		s := mustParse(t, `{"type":"record","name":"B","fields":[{"name":"xs","type":`+typ+`}]}`)
		assert.Empty(t, CheckRules(s), name)
	}
}

func varints(vs ...int64) []byte {
	var b []byte
	for _, v := range vs {
		b = binary.AppendVarint(b, v)
	}
	return b
}

func TestCodec_DecodeBlockCounts(t *testing.T) {
	t.Parallel()
	s := mustParse(t, `{"type":"record","name":"A","fields":[{"name":"xs","type":{"type":"array","items":"long"}}]}`)
	refused := map[string][]byte{
		"MinInt64":              varints(math.MinInt64, 0, 0),
		"MaxInt64 second block": varints(1, 7, math.MaxInt64, 1, 0),
		"MaxInt64":              varints(math.MaxInt64, 1, 0),
		"count over the rest":   varints(3, 1, 0),
		"negative size":         varints(-1, -1, 1, 0),
		"size over the rest":    varints(-1, 100, 1, 0),
		"size of huge":          varints(-1, math.MaxInt64, 1, 0),
		"overlong varint":       bytes.Repeat([]byte{0xff}, 11),
		"truncated after count": varints(-1),
	}
	for name, body := range refused {
		_, err := Decode(s, s, body)
		assert.Error(t, err, name)
	}
	out, err := Decode(s, s, varints(2, 7, 8, -1, 1, 9, 0))
	require.NoError(t, err, "обычный блок и блок с размером")
	var got map[string][]json.Number
	require.NoError(t, json.Unmarshal(out, &got))
	assert.Equal(t, []json.Number{"7", "8", "9"}, got["xs"])
}

// Элементы без байтов запрещены правилом каталога, но тело приходит из шины:
// разбор и тогда не должен выполнить больше шагов, чем байтов в теле.
func TestCodec_DecodeZeroSizeElementsBounded(t *testing.T) {
	t.Parallel()
	s := mustParse(t, `{"type":"record","name":"A","fields":[{"name":"xs","type":{"type":"array","items":"null"}}]}`)
	var body []byte
	for range 4096 {
		body = append(body, varints(4000)...)
	}
	start := time.Now()
	_, err := Decode(s, s, body)
	require.Error(t, err)
	assert.Less(t, time.Since(start), time.Second)
	for _, tail := range [][]byte{varints(math.MaxInt64), varints(1, math.MaxInt64)} {
		start := time.Now()
		_, err = Decode(s, s, tail)
		require.Error(t, err)
		assert.Less(t, time.Since(start), time.Second)
	}
}

// Предел один на всё тело, а не на блок: иначе блоки по два элемента
// складываются в квадрат длины.
func TestReader_BlockCountLimitAcrossBlocks(t *testing.T) {
	t.Parallel()
	r := &reader0{b: bytes.Repeat(varints(2), 10)}
	for {
		if _, err := r.blockCount(); err != nil {
			break
		}
	}
	assert.Less(t, r.off, len(r.b), "разбор остановился по пределу, а не по концу тела")
}
