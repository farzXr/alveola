package objstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"alveola/internal/platform/objectstore"
	"alveola/internal/scheduler/app/datareq"
)

// JournalPrefix — префикс журнала уничтожений ключей в бакете
// datalifecycle.bucket. Архивы выгрузки — под exports/, и удаление
// архивов организации журнала не задевает.
const JournalPrefix = "key-destructions/"

// JournalFormat — версия формата записи журнала.
const JournalFormat = "alveola-key-destruction/1"

// Journal — datareq.KeyJournal в объектном хранилище: объект на
// организацию, key-destructions/<tenant_id>.json. Хранилище вне
// резервируемой базы: восстановление копии PostgreSQL журнал не
// откатывает (FR-47a, R1.5.4).
type Journal struct {
	bucket *objectstore.Bucket
}

var _ datareq.KeyJournal = (*Journal)(nil)

// NewJournal — журнал в бакете b.
func NewJournal(b *objectstore.Bucket) *Journal { return &Journal{bucket: b} }

// record — запись в объекте: формат и поля datareq.KeyDestruction.
type record struct {
	Format string `json:"format"`
	datareq.KeyDestruction
}

// Record — datareq.KeyJournal.
func (j *Journal) Record(ctx context.Context, e datareq.KeyDestruction) error {
	raw, err := json.Marshal(record{Format: JournalFormat, KeyDestruction: e})
	if err != nil {
		return err
	}
	return j.bucket.Put(ctx, JournalPrefix+e.TenantID.String()+".json", bytes.NewReader(raw), int64(len(raw)),
		"application/json")
}

// List — datareq.KeyJournal.
func (j *Journal) List(ctx context.Context) ([]datareq.KeyDestruction, error) {
	keys, err := j.bucket.List(ctx, JournalPrefix)
	if err != nil {
		return nil, err
	}
	out := make([]datareq.KeyDestruction, 0, len(keys))
	for _, key := range keys {
		e, err := j.read(ctx, key)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

func (j *Journal) read(ctx context.Context, key string) (datareq.KeyDestruction, error) {
	r, _, err := j.bucket.Get(ctx, key)
	if err != nil {
		return datareq.KeyDestruction{}, err
	}
	defer r.Close() //nolint:errcheck // поток только читается
	raw, err := io.ReadAll(io.LimitReader(r, 1<<16))
	if err != nil {
		return datareq.KeyDestruction{}, fmt.Errorf("журнал уничтожений: %s: %w", key, err)
	}
	var rec record
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Format != JournalFormat {
		return datareq.KeyDestruction{}, fmt.Errorf("журнал уничтожений: %s: неизвестный формат записи", key)
	}
	return rec.KeyDestruction, nil
}
