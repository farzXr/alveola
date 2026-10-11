package msgbus

import (
	"encoding/json"
	"fmt"
	"time"
)

// Millis — момент времени в теле события. В Avro-схемах 06-data-contracts.md
// время — long с логическим типом timestamp-millis, поэтому в JSON тела
// (00-conventions.md, раздел 11.1) оно тоже число миллисекунд от начала
// эпохи UTC, а не строка RFC 3339: на R2 тот же набор полей кодируется
// Avro без преобразования значений. Точность — миллисекунды: более мелкие
// доли отбрасываются при кодировании.
//
// Необязательное время (["null", timestamp-millis]) — *Millis: nil
// кодируется как null.
type Millis struct {
	time.Time
}

// At возвращает Millis момента t, усечённого до миллисекунд, в UTC.
func At(t time.Time) Millis { return Millis{t.UTC().Truncate(time.Millisecond)} }

// AtPtr — At для необязательного поля: нулевое время даёт nil.
func AtPtr(t time.Time) *Millis {
	if t.IsZero() {
		return nil
	}
	m := At(t)
	return &m
}

// MarshalJSON кодирует момент числом миллисекунд.
func (m Millis) MarshalJSON() ([]byte, error) {
	return json.Marshal(m.UnixMilli())
}

// UnmarshalJSON разбирает число миллисекунд.
func (m *Millis) UnmarshalJSON(b []byte) error {
	var ms int64
	if err := json.Unmarshal(b, &ms); err != nil {
		return fmt.Errorf("timestamp-millis: ожидается число миллисекунд: %w", err)
	}
	m.Time = time.UnixMilli(ms).UTC()
	return nil
}
