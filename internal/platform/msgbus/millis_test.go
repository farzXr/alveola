package msgbus

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Время в теле события — число миллисекунд UTC, как timestamp-millis
// Avro-схем 06-data-contracts.md; null — для необязательного поля.
func TestMillis_JSON(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 1, 12, 0, 0, 123_456_789, time.FixedZone("MSK", 3*3600))
	body := struct {
		At       Millis  `json:"at"`
		Optional *Millis `json:"optional"`
		Set      *Millis `json:"set"`
	}{At: At(at), Set: AtPtr(at)}

	raw, err := json.Marshal(body)
	require.NoError(t, err)
	assert.JSONEq(t, `{"at":1790845200123,"optional":null,"set":1790845200123}`, string(raw))

	var back struct {
		At       Millis  `json:"at"`
		Optional *Millis `json:"optional"`
	}
	require.NoError(t, json.Unmarshal(raw, &back))
	assert.True(t, back.At.Equal(at.Truncate(time.Millisecond)))
	assert.Equal(t, time.UTC, back.At.Location())
	assert.Nil(t, back.Optional)
	assert.Nil(t, AtPtr(time.Time{}), "нулевое время — null")

	require.Error(t, json.Unmarshal([]byte(`{"at":"2026-10-01T12:00:00Z"}`), &back),
		"строка RFC 3339 — не timestamp-millis")
}
