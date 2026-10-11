package datareq

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// KeyDestruction — запись журнала уничтожений ключей (FR-47a, R1.5.4):
// организация, ключи которой уничтожены по заявке, — и после
// восстановления резервной копии базы их нужно уничтожить снова.
type KeyDestruction struct {
	TenantID  uuid.UUID `json:"tenant_id"`
	RequestID uuid.UUID `json:"request_id"`
	// RequestedAt — подача заявки на удаление: от неё отсчитывается срок
	// повторной заявки после восстановления.
	RequestedAt time.Time `json:"requested_at"`
	// RecordedAt — запись в журнал, непосредственно перед уничтожением.
	RecordedAt time.Time `json:"recorded_at"`
}

// KeyJournal — журнал уничтожений ключей ВНЕ резервируемой базы
// (adapter/objstore.Journal: объектное хранилище,
// key-destructions/<организация>.json).
//
// Резервная копия PostgreSQL содержит обёрнутые ключи организаций
// (platform.tenant_keys, R0.8.1) — и журнал аудита, где записано их
// уничтожение. Копия, восстановленная на момент до уничтожения, вернула
// бы и ключи, и строки, а запись об уничтожении исчезла бы вместе с
// откатом базы. Журнал вне базы переживает восстановление: после него
// alveola data replay-deletions уничтожает ключи по журналу снова и
// заново исполняет заявки на удаление (deploy/staging/restore.sh).
type KeyJournal interface {
	// Record записывает (перезаписывает) запись организации; идемпотентно.
	Record(ctx context.Context, e KeyDestruction) error
	// List — все записи журнала.
	List(ctx context.Context) ([]KeyDestruction, error)
}

// ErrNoKeyJournal — журнал уничтожений не настроен (datalifecycle.bucket):
// без записи в журнал ключ не уничтожается — иначе восстановленная копия
// вернула бы его без следа (шаг tenant_keys повторяется).
var ErrNoKeyJournal = errors.New("scheduler: журнал уничтожений ключей не настроен (datalifecycle.bucket)")

// SagaActor — субъект уничтожения ключа сагой в журнале аудита.
const SagaActor = "scheduler.data_deletion"
