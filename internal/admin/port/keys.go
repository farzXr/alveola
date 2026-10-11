package port

import (
	"context"

	"github.com/google/uuid"
)

// KeyDestruction — уничтожение ключей организации с записью в журнал
// аудита (admin.proto, DestroyTenantKeys; FR-47a, US-707; R1.5.4).
// Вызывают шаг tenant_keys саги удаления данных организации и повтор
// журнала уничтожений после восстановления резервной копии.
type KeyDestruction interface {
	// DestroyTenantKeys удаляет все версии ключа организации и в той же
	// транзакции пишет запись TENANT_KEYS_DESTROYED с субъектом и
	// основанием. Идемпотентно: ключей уже нет — пустой ответ без новой
	// записи журнала.
	DestroyTenantKeys(ctx context.Context, req DestroyTenantKeysRequest) (DestroyTenantKeysResponse, error)
}

// KeyDestroyer — субъект уничтожения ключа (alveola.common.v1.ActorType
// без префикса): автоматика (сага удаления) либо оператор платформы
// (повтор журнала после восстановления копии).
type KeyDestroyer string

// Субъекты уничтожения.
const (
	KeyDestroyerSystem   KeyDestroyer = "SYSTEM"
	KeyDestroyerOperator KeyDestroyer = "PLATFORM_OPERATOR"
)

// KeyDestructionReason — основание уничтожения (reason_code журнала,
// закрытый перечень).
type KeyDestructionReason string

// Основания уничтожения.
const (
	// KeyReasonOrganizationDeletion — исполнение заявки организации на
	// удаление данных (FR-47).
	KeyReasonOrganizationDeletion KeyDestructionReason = "ORGANIZATION_DELETION_REQUEST"
	// KeyReasonRestoreReplay — повтор журнала уничтожений после
	// восстановления резервной копии (FR-47a).
	KeyReasonRestoreReplay KeyDestructionReason = "RESTORE_REPLAY"
)

// DestroyTenantKeysRequest — alveola.admin.v1.DestroyTenantKeysRequest.
type DestroyTenantKeysRequest struct {
	TenantID uuid.UUID
	// DestroyedBy, DestroyedByID — субъект: тип и идентификатор (имя
	// задания автоматики либо идентификатор оператора платформы).
	DestroyedBy   KeyDestroyer
	DestroyedByID string
	Reason        KeyDestructionReason
	// DataRequestID — заявка на удаление, по которой уничтожается ключ
	// (correlation_id записи журнала).
	DataRequestID uuid.UUID
}

// DestroyTenantKeysResponse — alveola.admin.v1.DestroyTenantKeysResponse.
type DestroyTenantKeysResponse struct {
	// DestroyedVersions — уничтоженные версии ключа; пусто — ключей уже
	// не было.
	DestroyedVersions []int32
	// AuditID — запись журнала; uuid.Nil — запись не понадобилась.
	AuditID uuid.UUID
}
