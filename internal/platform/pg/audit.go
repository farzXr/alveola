package pg

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// auditWriterRole — роль записи журнала аудита: только INSERT в
// audit.audit_log (миграция 0020701_audit_log.sql). В реестр служебных
// доступов не входит и через InSystemTx недоступна: писать журнал может
// только AuditPool.
const auditWriterRole = "alveola_audit_writer"

// AuditPool — доступ к журналу аудита с правом INSERT, но не UPDATE,
// DELETE и SELECT (tenant-isolation.md, раздел 2.1). Используется только
// репозиторием журнала модуля admin (10j/08-audit-repository.puml).
//
// Отдельного пула соединений нет: та же пара «пользователь alveola +
// SET LOCAL ROLE alveola_audit_writer» в каждой транзакции даёт тот же
// набор прав, что отдельный пул под отдельным пользователем, без второго
// пароля и второго лимита соединений.
type AuditPool struct {
	pool *pgxpool.Pool
}

// AuditPool возвращает доступ к журналу аудита.
func (p *Pool) AuditPool() *AuditPool {
	return &AuditPool{pool: p.pool}
}

// InTx выполняет fn в транзакции под ролью alveola_audit_writer. Внутри
// доступна только вставка в audit.audit_log без RETURNING: чтение роли
// не выдано.
func (a *AuditPool) InTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return inTx(ctx, a.pool, func(tx pgx.Tx) error {
		if err := setLocalRole(ctx, tx, auditWriterRole); err != nil {
			return err
		}
		return fn(tx)
	})
}

// EnterAuditWriter переключает транзакцию tx на роль записи журнала
// аудита (SET LOCAL ROLE): действие и его запись в журнале — одна
// транзакция (уничтожение ключа организации, R1.5.4). Чтения роли не
// выдано; после переключения в транзакции — только вставка в
// audit.audit_log.
func EnterAuditWriter(ctx context.Context, tx pgx.Tx) error {
	return setLocalRole(ctx, tx, auditWriterRole)
}
