package mqtt

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Признак живости симулятора и прошивки (R0.3.10) разбирается; всё, что
// не признак, отбрасывается.
func TestParse(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	got, err := Parse("devices/"+id.String()+"/heartbeat",
		[]byte(`{"sent_at":1790845200000,"firmware_version":"0.1.0","uptime_sec":42,"rssi_dbm":-61}`))
	require.NoError(t, err)
	assert.Equal(t, id, got)
	_, err = Parse("devices/"+id.String()+"/heartbeat", []byte(`{}`))
	require.NoError(t, err, "все поля тела справочные")

	for topic, payload := range map[string]string{
		"devices/" + id.String() + "/telemetry":   `{}`,
		"devices/not-a-uuid/heartbeat":            `{}`,
		"devices/" + id.String() + "/heartbeat":   `не json`,
		"devices/" + id.String() + "/heartbeat/x": `{}`,
	} {
		_, err := Parse(topic, []byte(payload))
		assert.Error(t, err, topic)
	}
	_, err = Parse("devices/"+id.String()+"/heartbeat", []byte(`{} {}`))
	assert.Error(t, err, "после объекта — данные")
}
