package outbox

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessage_Validate(t *testing.T) {
	t.Parallel()
	event := Message{Key: "k", Kind: KindDomainEvent, Topic: "t.v1", EventType: "e", Payload: json.RawMessage(`{}`)}
	relation := Message{Key: "k", Kind: KindRelation, Op: OpDelete, Payload: json.RawMessage(`{}`)}

	cases := []struct {
		name string
		mod  func(m Message) Message
		base Message
		want error
	}{
		{"доменное событие", func(m Message) Message { return m }, event, nil},
		{"отношение", func(m Message) Message { return m }, relation, nil},
		{"пустой ключ", func(m Message) Message { m.Key = ""; return m }, event, ErrEmptyKey},
		{"событие без топика", func(m Message) Message { m.Topic = ""; return m }, event, ErrMissingTopic},
		{"событие без типа", func(m Message) Message { m.EventType = ""; return m }, event, ErrMissingTopic},
		{"операция у события", func(m Message) Message { m.Op = OpWrite; return m }, event, ErrInvalidOp},
		{"отношение без операции", func(m Message) Message { m.Op = ""; return m }, relation, ErrInvalidOp},
		{"неизвестная операция", func(m Message) Message { m.Op = "UPSERT"; return m }, relation, ErrInvalidOp},
		{"неизвестный вид", func(m Message) Message { m.Kind = "COMMAND"; return m }, event, ErrInvalidKind},
		{"тело не JSON", func(m Message) Message { m.Payload = json.RawMessage(`{`); return m }, event, ErrInvalidJSON},
		{"пустое тело", func(m Message) Message { m.Payload = nil; return m }, event, ErrInvalidJSON},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.mod(tc.base).validate()
			if tc.want == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tc.want)
		})
	}
}

// Имя схемы вставляется в текст запроса, поэтому всё, кроме имён схем
// комплекта, отвергается до первого запроса.
func TestTable_Validate(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"tenants", "devices", "rules", "testkit", "a_1"} {
		assert.NoError(t, Table(ok).validate(), ok)
	}
	for _, bad := range []string{"", "Rules", "rules.outbox", `rules"; DROP TABLE x; --`, "1rules", strings.Repeat("a", 64)} {
		assert.ErrorIs(t, Table(bad).validate(), ErrInvalidTable, bad)
	}
	assert.Equal(t, "rules.outbox", Table("rules").String())
	assert.Equal(t, `"rules"."outbox"`, Table("rules").ident())
}

func TestNewWriter_RejectsInvalidTable(t *testing.T) {
	t.Parallel()
	_, err := NewWriter("bad name", nil)
	require.ErrorIs(t, err, ErrInvalidTable)
}

func TestTruncate(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "абв", truncate("абвгд", 3), "обрезка по символам, а не по байтам")
	assert.Equal(t, "аб", truncate("аб", 3))
}
