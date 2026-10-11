// Package keyshred — уничтожение ключей организации с записью в журнал
// аудита (FR-47a, US-707; R1.5.4; crypto-shredding,
// 08-threat-model-and-data-protection.md).
//
// Ключ организации шифрует её персональные данные (FR-28c, R0.8.1).
// Удаление строк его версий из platform.tenant_keys делает шифротексты
// организации нечитаемыми везде: в строках, которые сага удаления не
// достала, и в резервных копиях — при условии, что после восстановления
// копии уничтожение повторено по журналу уничтожений вне базы (сага —
// internal/scheduler/app/datareq, повтор — alveola data replay-deletions).
//
// Уничтожение и запись журнала аудита — одна транзакция: ключ не
// исчезает без записи, а запись не появляется без уничтожения. Роль
// alveola_key_shredder (строка И-14) удаляет ключи организации из
// контекста, затем SET LOCAL ROLE alveola_audit_writer — вставка записи.
package keyshred

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/admin/app/audit"
	"alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/pg"
)

// ActionTenantKeysDestroyed — действие журнала (alveola.admin.v1.AdminAction
// без префикса). В закрытый перечень действий консоли (domain.AdminActions)
// оно не входит: его пишет не операция консоли, а уничтожение ключей, и
// RecordAdminAction его не принимает. Журнал операторов консоли
// (supportListAuditLog) выдаёт только записи сотрудников — повтор журнала
// уничтожений оператором восстановления копии; запись саги удаления
// (субъект SYSTEM) в нём не показывается (adapter/repo.AuditReader.Query).
const ActionTenantKeysDestroyed = "TENANT_KEYS_DESTROYED"

// TargetOrganization — тип объекта записи журнала: ключи принадлежат
// организации, объект — она (target_id — её идентификатор), как у
// блокировки в консоли поддержки.
const TargetOrganization = "organization"

// TxAppender — запись журнала в транзакции действия
// (adapter/repo.AuditRepo.AppendTx: переключает транзакцию на роль
// записи журнала).
type TxAppender interface {
	AppendTx(ctx context.Context, tx pgx.Tx, e audit.Entry) error
}

// Service — уничтожение ключей (port.KeyDestruction).
type Service struct {
	pool  *pg.Pool
	audit TxAppender
	clock clock.Clock
}

var _ port.KeyDestruction = (*Service)(nil)

// New собирает сервис.
func New(pool *pg.Pool, a TxAppender, clk clock.Clock) *Service {
	return &Service{pool: pool, audit: a, clock: clk}
}

// errInvalid — запрос без обязательных полей.
var errInvalid = errors.New("admin: уничтожение ключей: неполный запрос")

// DestroyTenantKeys — port.KeyDestruction.
func (s *Service) DestroyTenantKeys(ctx context.Context, req port.DestroyTenantKeysRequest) (port.DestroyTenantKeysResponse, error) {
	if err := validate(req); err != nil {
		return port.DestroyTenantKeysResponse{}, err
	}
	var out port.DestroyTenantKeysResponse
	// И-14 tenant-isolation.md: уничтожение ключей организации.
	err := s.pool.InSystemTenantTx(ctx, pg.RoleKeyShredder, req.TenantID, func(tx pgx.Tx) error {
		versions, err := pgkeys.Destroy(ctx, tx)
		if err != nil || len(versions) == 0 {
			return err
		}
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		e := audit.Entry{
			AuditID: id, TenantID: req.TenantID,
			Actor:  audit.Actor{Type: audit.ActorType(req.DestroyedBy), ID: req.DestroyedByID},
			Action: ActionTenantKeysDestroyed, TargetType: TargetOrganization, TargetID: req.TenantID.String(),
			ReasonCode: string(req.Reason), Phase: audit.PhaseSingle, CorrelationID: req.DataRequestID,
			Outcome: audit.OutcomeSucceeded, OccurredAt: s.clock.Now().UTC(),
		}
		if err := s.audit.AppendTx(ctx, tx, e); err != nil {
			return err
		}
		out = port.DestroyTenantKeysResponse{DestroyedVersions: versions, AuditID: id}
		return nil
	})
	if err != nil {
		return port.DestroyTenantKeysResponse{}, fmt.Errorf("admin: уничтожение ключей организации %s: %w", req.TenantID, err)
	}
	return out, nil
}

func validate(req port.DestroyTenantKeysRequest) error {
	ok := req.TenantID != uuid.Nil && req.DataRequestID != uuid.Nil && req.DestroyedByID != ""
	switch req.DestroyedBy {
	case port.KeyDestroyerSystem, port.KeyDestroyerOperator:
	default:
		ok = false
	}
	switch req.Reason {
	case port.KeyReasonOrganizationDeletion, port.KeyReasonRestoreReplay:
	default:
		ok = false
	}
	if !ok {
		return apperr.Wrap(apperr.Invalid, errInvalid)
	}
	return nil
}
