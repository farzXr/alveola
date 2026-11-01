package avro

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"

	"github.com/hamba/avro/v2"
)

// Encode переводит тело события из JSON (поля Avro-схемы, 00-conventions.md,
// раздел 11.1) в двоичный Avro по схеме s.
//
// Правила JSON: timestamp-millis — число миллисекунд, необязательное поле
// (["null", …]) — null или значение без обёртки, вариант объединения
// записей определяется по составу полей (поля других вариантов в объекте
// отсутствуют), null вместо массива или map — пустой (nil Go). Поле объекта, которого нет в
// схеме, — ошибка: тело расходится с контрактом. Отсутствующее поле
// получает значение по умолчанию схемы; без умолчания — ошибка.
func (s *Schema) Encode(payload []byte) ([]byte, error) {
	v, err := decodeJSON(payload)
	if err != nil {
		return nil, fmt.Errorf("avro: тело не JSON: %w", err)
	}
	var buf bytes.Buffer
	if err := encode(&buf, s.schema, v, s.Name()); err != nil {
		return nil, fmt.Errorf("avro: %s: %w", s.Name(), err)
	}
	return buf.Bytes(), nil
}

// Decode читает двоичный Avro по схеме записавшего writer и возвращает
// тело в JSON, спроецированное на схему читателя reader (06, раздел 6.1).
// reader = nil — без проекции (тело по схеме записавшего).
func Decode(writer, reader *Schema, data []byte) ([]byte, error) {
	out, _, err := DecodeReporting(writer, reader, data)
	return out, err
}

// DecodeReporting — Decode, который также возвращает полные имена
// перечислений, чей символ читателю неизвестен и заменён умолчанием
// (UNKNOWN): потребитель такое сообщение не отбрасывает молча, а считает
// (06, раздел 6.1, event_unknown_enum_total).
func DecodeReporting(writer, reader *Schema, data []byte) ([]byte, []string, error) {
	r := &reader0{b: data}
	v, err := decode(r, writer.schema)
	if err != nil {
		return nil, nil, fmt.Errorf("avro: чтение по схеме %s: %w", writer.Name(), err)
	}
	if r.off != len(r.b) {
		return nil, nil, fmt.Errorf("avro: чтение по схеме %s: лишние %d байт", writer.Name(), len(r.b)-r.off)
	}
	var p projector
	if reader != nil {
		if v, err = p.project(reader.schema, v, reader.Name()); err != nil {
			return nil, nil, fmt.Errorf("avro: проекция на схему %s: %w", reader.Name(), err)
		}
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, nil, fmt.Errorf("avro: тело в JSON: %w", err)
	}
	return out, p.unknown, nil
}

// magic — первый байт формата Confluent (06-data-contracts.md, раздел
// 3.0: schema_id заголовка дублирует префикс тела).
const magic = 0

// Frame — тело в формате Confluent: байт 0, идентификатор схемы (int32,
// big-endian) и двоичный Avro.
func Frame(id int32, body []byte) []byte {
	out := make([]byte, 5, 5+len(body))
	out[0] = magic
	binary.BigEndian.PutUint32(out[1:], uint32(id)) // #nosec G115 -- идентификатор реестра неотрицателен, преобразование без потерь
	return append(out, body...)
}

// Unframe разбирает формат Confluent; ok = false — тело не в нём (JSON
// шины без реестра: dev, записи до R2.2.3). Первый байт JSON-объекта —
// «{» или пробел, не 0.
func Unframe(b []byte) (id int32, body []byte, ok bool) {
	if len(b) < 5 || b[0] != magic {
		return 0, nil, false
	}
	return int32(binary.BigEndian.Uint32(b[1:5])), b[5:], true // #nosec G115 -- обратное преобразование Frame
}

func decodeJSON(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if d.More() {
		return nil, errors.New("после значения JSON есть данные")
	}
	return v, nil
}

func deref(t avro.Schema) avro.Schema {
	for {
		r, ok := t.(*avro.RefSchema)
		if !ok {
			return t
		}
		t = r.Schema()
	}
}

// defaultValue — умолчание поля в представлении JSON-значения кодека.
func defaultValue(f *avro.Field) (any, error) {
	d := f.Default()
	if d == nil {
		return nil, nil
	}
	b, err := json.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("умолчание поля %s: %w", f.Name(), err)
	}
	return decodeJSON(b)
}

// --- запись ---------------------------------------------------------------

func encode(w *bytes.Buffer, t avro.Schema, v any, at string) error {
	t = deref(t)
	switch s := t.(type) {
	case *avro.NullSchema:
		if v != nil {
			return fmt.Errorf("%s: ожидался null, получено %T", at, v)
		}
		return nil
	case *avro.PrimitiveSchema:
		return encodePrimitive(w, s.Type(), v, at)
	case *avro.EnumSchema:
		str, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: перечисление %s — ожидалась строка, получено %T", at, s.FullName(), v)
		}
		for i, sym := range s.Symbols() {
			if sym == str {
				writeLong(w, int64(i))
				return nil
			}
		}
		return fmt.Errorf("%s: %q — не символ перечисления %s", at, str, s.FullName())
	case *avro.RecordSchema:
		obj, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: запись %s — ожидался объект, получено %T", at, s.FullName(), v)
		}
		known := make(map[string]bool, len(s.Fields()))
		for _, f := range s.Fields() {
			known[f.Name()] = true
			fv, present := obj[f.Name()]
			if !present {
				if !f.HasDefault() {
					return fmt.Errorf("%s.%s: поле обязательно (умолчания нет)", at, f.Name())
				}
				d, err := defaultValue(f)
				if err != nil {
					return err
				}
				fv = d
			}
			if err := encode(w, f.Type(), fv, at+"."+f.Name()); err != nil {
				return err
			}
		}
		for k := range obj {
			if !known[k] {
				return fmt.Errorf("%s.%s: поля нет в схеме %s", at, k, s.FullName())
			}
		}
		return nil
	case *avro.UnionSchema:
		i, err := branch(s, v, at)
		if err != nil {
			return err
		}
		writeLong(w, int64(i))
		return encode(w, s.Types()[i], v, at)
	case *avro.ArraySchema:
		// null — пустой массив: nil-срез Go кодируется в JSON как null.
		arr, ok := v.([]any)
		if !ok && v != nil {
			return fmt.Errorf("%s: массив — ожидался массив JSON, получено %T", at, v)
		}
		if len(arr) > 0 {
			writeLong(w, int64(len(arr)))
			for i, e := range arr {
				if err := encode(w, s.Items(), e, fmt.Sprintf("%s[%d]", at, i)); err != nil {
					return err
				}
			}
		}
		writeLong(w, 0)
		return nil
	case *avro.MapSchema:
		// null — пустой map: nil-map Go кодируется в JSON как null.
		obj, ok := v.(map[string]any)
		if !ok && v != nil {
			return fmt.Errorf("%s: map — ожидался объект, получено %T", at, v)
		}
		if len(obj) > 0 {
			keys := make([]string, 0, len(obj))
			for k := range obj {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			writeLong(w, int64(len(keys)))
			for _, k := range keys {
				writeBytes(w, []byte(k))
				if err := encode(w, s.Values(), obj[k], at+"["+k+"]"); err != nil {
					return err
				}
			}
		}
		writeLong(w, 0)
		return nil
	default:
		return fmt.Errorf("%s: тип %s кодеком не поддерживается", at, t.Type())
	}
}

func encodePrimitive(w *bytes.Buffer, typ avro.Type, v any, at string) error {
	switch typ {
	case avro.Null:
		if v != nil {
			return fmt.Errorf("%s: ожидался null, получено %T", at, v)
		}
		return nil
	case avro.Boolean:
		b, ok := v.(bool)
		if !ok {
			return fmt.Errorf("%s: ожидалось boolean, получено %T", at, v)
		}
		if b {
			w.WriteByte(1)
		} else {
			w.WriteByte(0)
		}
		return nil
	case avro.Int, avro.Long:
		n, ok := v.(json.Number)
		if !ok {
			return fmt.Errorf("%s: ожидалось целое, получено %T", at, v)
		}
		bits := 64
		if typ == avro.Int {
			bits = 32
		}
		i, err := strconv.ParseInt(n.String(), 10, bits)
		if err != nil {
			return fmt.Errorf("%s: %s — не %s: %w", at, n, typ, err)
		}
		writeLong(w, i)
		return nil
	case avro.Float, avro.Double:
		n, ok := v.(json.Number)
		if !ok {
			return fmt.Errorf("%s: ожидалось число, получено %T", at, v)
		}
		if typ == avro.Float {
			f, err := strconv.ParseFloat(n.String(), 32)
			if err != nil {
				return fmt.Errorf("%s: %s — не float: %w", at, n, err)
			}
			var b [4]byte
			binary.LittleEndian.PutUint32(b[:], math.Float32bits(float32(f)))
			w.Write(b[:])
			return nil
		}
		f, err := strconv.ParseFloat(n.String(), 64)
		if err != nil {
			return fmt.Errorf("%s: %s — не double: %w", at, n, err)
		}
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], math.Float64bits(f))
		w.Write(b[:])
		return nil
	case avro.String:
		str, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: ожидалась строка, получено %T", at, v)
		}
		writeBytes(w, []byte(str))
		return nil
	case avro.Bytes:
		// []byte в JSON Go — base64 (encoding/json).
		str, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: ожидались bytes (base64), получено %T", at, v)
		}
		b, err := base64.StdEncoding.DecodeString(str)
		if err != nil {
			return fmt.Errorf("%s: bytes не base64: %w", at, err)
		}
		writeBytes(w, b)
		return nil
	case avro.Record, avro.Error, avro.Ref, avro.Enum, avro.Array, avro.Map, avro.Union, avro.Fixed:
		// Составные типы кодирует encode, сюда они не попадают.
		return fmt.Errorf("%s: тип %s — не примитивный", at, typ)
	default:
		return fmt.Errorf("%s: тип %s кодеком не поддерживается", at, typ)
	}
}

// branch — вариант объединения для значения JSON: null — ветвь null,
// иначе первая ветвь, которой значение подходит. Две подходящие записи —
// неоднозначность (тело не определяет вариант).
func branch(u *avro.UnionSchema, v any, at string) (int, error) {
	found := -1
	for i, t := range u.Types() {
		if !fits(t, v) {
			continue
		}
		if found < 0 {
			found = i
			if _, rec := deref(t).(*avro.RecordSchema); !rec {
				return i, nil
			}
			continue
		}
		if _, rec := deref(t).(*avro.RecordSchema); rec {
			return 0, fmt.Errorf("%s: значение подходит нескольким вариантам объединения", at)
		}
	}
	if found < 0 {
		return 0, fmt.Errorf("%s: значение %T не подходит ни одному варианту объединения", at, v)
	}
	return found, nil
}

// fits — значение JSON допустимо для типа (без рекурсивной проверки
// значений полей: ошибку внутри варианта покажет запись).
func fits(t avro.Schema, v any) bool {
	t = deref(t)
	switch s := t.(type) {
	case *avro.NullSchema:
		return v == nil
	case *avro.PrimitiveSchema:
		switch s.Type() {
		case avro.Null:
			return v == nil
		case avro.Boolean:
			_, ok := v.(bool)
			return ok
		case avro.Int, avro.Long:
			n, ok := v.(json.Number)
			if !ok {
				return false
			}
			bits := 64
			if s.Type() == avro.Int {
				bits = 32
			}
			_, err := strconv.ParseInt(n.String(), 10, bits)
			return err == nil
		case avro.Float, avro.Double:
			_, ok := v.(json.Number)
			return ok
		case avro.String, avro.Bytes:
			_, ok := v.(string)
			return ok
		case avro.Record, avro.Error, avro.Ref, avro.Enum, avro.Array, avro.Map, avro.Union, avro.Fixed:
			return false
		}
		return false
	case *avro.EnumSchema:
		str, ok := v.(string)
		if !ok {
			return false
		}
		for _, sym := range s.Symbols() {
			if sym == str {
				return true
			}
		}
		return false
	case *avro.RecordSchema:
		obj, ok := v.(map[string]any)
		if !ok {
			return false
		}
		known := make(map[string]bool, len(s.Fields()))
		for _, f := range s.Fields() {
			known[f.Name()] = true
			if _, present := obj[f.Name()]; !present && !f.HasDefault() {
				return false
			}
		}
		for k := range obj {
			if !known[k] {
				return false
			}
		}
		return true
	case *avro.ArraySchema:
		_, ok := v.([]any)
		return ok
	case *avro.MapSchema:
		_, ok := v.(map[string]any)
		return ok
	}
	return false
}

func writeLong(w *bytes.Buffer, v int64) {
	var b [binary.MaxVarintLen64]byte
	n := binary.PutVarint(b[:], v) // zigzag, как в спецификации Avro
	w.Write(b[:n])
}

func writeBytes(w *bytes.Buffer, b []byte) {
	writeLong(w, int64(len(b)))
	w.Write(b)
}

// --- чтение ---------------------------------------------------------------

type reader0 struct {
	b   []byte
	off int
	// items — элементов контейнеров прочитано: их не больше байтов тела,
	// даже если элемент байтов не занимает.
	items int64
}

var errShort = errors.New("данные оборваны")

func (r *reader0) long() (int64, error) {
	v, n := binary.Varint(r.b[r.off:])
	if n <= 0 {
		return 0, errShort
	}
	r.off += n
	return v, nil
}

func (r *reader0) take(n int64) ([]byte, error) {
	if n < 0 || n > int64(len(r.b)-r.off) {
		return nil, errShort
	}
	out := r.b[r.off : r.off+int(n)]
	r.off += int(n)
	return out, nil
}

func (r *reader0) bytes() ([]byte, error) {
	n, err := r.long()
	if err != nil {
		return nil, err
	}
	return r.take(n)
}

// blockCount — счётчик блока массива или map; отрицательный счётчик
// сопровождается размером блока в байтах (спецификация Avro). Счётчик приходит
// из тела и ограничен: элемент занимает хотя бы байт, поэтому элементов во всём
// теле не больше его длины. Предел держит и контейнер из элементов без байтов
// (правило CheckRules запрещает их в каталоге), иначе цикл шёл бы по счётчику.
func (r *reader0) blockCount() (int64, error) {
	n, err := r.long()
	if err != nil {
		return 0, err
	}
	if n < 0 {
		// -MinInt64 переполняется и остаётся отрицательным.
		if n == math.MinInt64 {
			return 0, errShort
		}
		size, err := r.long()
		if err != nil {
			return 0, err
		}
		if size < 0 || size > int64(len(r.b)-r.off) {
			return 0, errShort
		}
		n = -n
	}
	if n > int64(len(r.b))-r.items {
		return 0, errShort
	}
	r.items += n
	return n, nil
}

func decode(r *reader0, t avro.Schema) (any, error) {
	t = deref(t)
	switch s := t.(type) {
	case *avro.NullSchema:
		return nil, nil
	case *avro.PrimitiveSchema:
		return decodePrimitive(r, s.Type())
	case *avro.EnumSchema:
		i, err := r.long()
		if err != nil {
			return nil, err
		}
		syms := s.Symbols()
		if i < 0 || i >= int64(len(syms)) {
			return nil, fmt.Errorf("индекс %d вне перечисления %s", i, s.FullName())
		}
		return syms[i], nil
	case *avro.RecordSchema:
		obj := make(map[string]any, len(s.Fields()))
		for _, f := range s.Fields() {
			v, err := decode(r, f.Type())
			if err != nil {
				return nil, fmt.Errorf("%s: %w", f.Name(), err)
			}
			obj[f.Name()] = v
		}
		return obj, nil
	case *avro.UnionSchema:
		i, err := r.long()
		if err != nil {
			return nil, err
		}
		if i < 0 || i >= int64(len(s.Types())) {
			return nil, fmt.Errorf("индекс %d вне объединения", i)
		}
		bt := s.Types()[i]
		v, err := decode(r, bt)
		if err != nil || v == nil {
			return v, err
		}
		return named{name: typeName(bt), v: v}, nil
	case *avro.ArraySchema:
		out := []any{}
		for {
			n, err := r.blockCount()
			if err != nil {
				return nil, err
			}
			if n == 0 {
				return out, nil
			}
			for ; n > 0; n-- {
				v, err := decode(r, s.Items())
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			}
		}
	case *avro.MapSchema:
		out := map[string]any{}
		for {
			n, err := r.blockCount()
			if err != nil {
				return nil, err
			}
			if n == 0 {
				return out, nil
			}
			for ; n > 0; n-- {
				k, err := r.bytes()
				if err != nil {
					return nil, err
				}
				v, err := decode(r, s.Values())
				if err != nil {
					return nil, err
				}
				out[string(k)] = v
			}
		}
	default:
		return nil, fmt.Errorf("тип %s кодеком не поддерживается", t.Type())
	}
}

func decodePrimitive(r *reader0, typ avro.Type) (any, error) {
	switch typ {
	case avro.Null:
		return nil, nil
	case avro.Boolean:
		b, err := r.take(1)
		if err != nil {
			return nil, err
		}
		return b[0] != 0, nil
	case avro.Int, avro.Long:
		v, err := r.long()
		if err != nil {
			return nil, err
		}
		return json.Number(strconv.FormatInt(v, 10)), nil
	case avro.Float:
		b, err := r.take(4)
		if err != nil {
			return nil, err
		}
		// Кратчайшая запись float32: 22.1, а не 22.100000381469727 —
		// потребитель с float64 получает то же число, что записал
		// производитель.
		f := math.Float32frombits(binary.LittleEndian.Uint32(b))
		return json.Number(strconv.FormatFloat(float64(f), 'g', -1, 32)), nil
	case avro.Double:
		b, err := r.take(8)
		if err != nil {
			return nil, err
		}
		return json.Number(strconv.FormatFloat(math.Float64frombits(binary.LittleEndian.Uint64(b)), 'g', -1, 64)), nil
	case avro.String:
		b, err := r.bytes()
		if err != nil {
			return nil, err
		}
		return string(b), nil
	case avro.Bytes:
		b, err := r.bytes()
		if err != nil {
			return nil, err
		}
		return base64.StdEncoding.EncodeToString(b), nil
	case avro.Record, avro.Error, avro.Ref, avro.Enum, avro.Array, avro.Map, avro.Union, avro.Fixed:
		return nil, fmt.Errorf("тип %s — не примитивный", typ)
	default:
		return nil, fmt.Errorf("тип %s кодеком не поддерживается", typ)
	}
}

// named — значение варианта объединения с именем ветви записавшего:
// проекция выбирает ветвь читателя с тем же именем (правило разрешения
// объединений Avro), а не угадывает её по составу полей. В JSON —
// значение без обёртки.
type named struct {
	name string
	v    any
}

func (n named) MarshalJSON() ([]byte, error) { return json.Marshal(n.v) }

// typeName — имя типа для сопоставления ветвей: полное имя именованного
// типа или имя примитива.
func typeName(t avro.Schema) string {
	t = deref(t)
	if n, ok := t.(avro.NamedSchema); ok {
		return n.FullName()
	}
	return string(t.Type())
}

// --- проекция на схему читателя ----------------------------------------

// projector — проекция значения записавшего на схему читателя; unknown —
// перечисления, символ которых заменён умолчанием.
type projector struct {
	unknown []string
}

func (p *projector) project(t avro.Schema, v any, at string) (any, error) {
	t = deref(t)
	if n, ok := v.(named); ok {
		if u, isUnion := t.(*avro.UnionSchema); isUnion {
			for _, bt := range u.Types() {
				if typeName(bt) == n.name {
					return p.project(bt, n.v, at)
				}
			}
		}
		v = n.v
	}
	switch s := t.(type) {
	case *avro.EnumSchema:
		str, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s: перечисление %s — значение %T", at, s.FullName(), v)
		}
		for _, sym := range s.Symbols() {
			if sym == str {
				return str, nil
			}
		}
		if d := s.Default(); d != "" {
			p.unknown = append(p.unknown, s.FullName())
			return d, nil
		}
		return nil, fmt.Errorf("%s: символа %q нет в перечислении %s, умолчания нет", at, str, s.FullName())
	case *avro.RecordSchema:
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: запись %s — значение %T", at, s.FullName(), v)
		}
		out := make(map[string]any, len(s.Fields()))
		for _, f := range s.Fields() {
			fv, present := obj[f.Name()]
			if !present {
				if !f.HasDefault() {
					return nil, fmt.Errorf("%s.%s: у записавшего поля нет, умолчания у читателя нет", at, f.Name())
				}
				d, err := defaultValue(f)
				if err != nil {
					return nil, err
				}
				out[f.Name()] = d
				continue
			}
			pv, err := p.project(f.Type(), fv, at+"."+f.Name())
			if err != nil {
				return nil, err
			}
			out[f.Name()] = pv
		}
		return out, nil
	case *avro.UnionSchema:
		if v == nil {
			for _, u := range s.Types() {
				if isNull(u) {
					return nil, nil
				}
			}
			return nil, fmt.Errorf("%s: null, а в объединении читателя нет null", at)
		}
		// Вариант читателя — первый, которому значение подходит после
		// проекции (запись записавшего может нести поля, неизвестные
		// читателю).
		var firstErr error
		for _, u := range s.Types() {
			if isNull(u) {
				continue
			}
			pv, err := p.project(u, v, at)
			if err == nil && fits(u, pv) {
				return pv, nil
			}
			if firstErr == nil && err != nil {
				firstErr = err
			}
		}
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, fmt.Errorf("%s: значение не подходит ни одному варианту объединения читателя", at)
	case *avro.ArraySchema:
		arr, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("%s: массив — значение %T", at, v)
		}
		out := make([]any, len(arr))
		for i, e := range arr {
			pv, err := p.project(s.Items(), e, fmt.Sprintf("%s[%d]", at, i))
			if err != nil {
				return nil, err
			}
			out[i] = pv
		}
		return out, nil
	case *avro.MapSchema:
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: map — значение %T", at, v)
		}
		out := make(map[string]any, len(obj))
		for k, e := range obj {
			pv, err := p.project(s.Values(), e, at+"["+k+"]")
			if err != nil {
				return nil, err
			}
			out[k] = pv
		}
		return out, nil
	case *avro.NullSchema:
		if v != nil {
			return nil, fmt.Errorf("%s: ожидался null", at)
		}
		return nil, nil
	default:
		return v, nil
	}
}

// isNull — тип null (в hamba/avro — NullSchema, не PrimitiveSchema).
func isNull(t avro.Schema) bool {
	_, ok := deref(t).(*avro.NullSchema)
	return ok
}
