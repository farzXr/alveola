// Package repeat — планирование напоминаний по неподтверждённой тревоге
// (C4 L4 10c/11-repeat-scheduler.puml; решение Р-3: напоминаниями владеет
// Monitoring & Rules, Notifications только доставляет).
//
// Напоминание — задание river в очереди схемы rules, поставленное в той
// же транзакции, что и создание тревоги (или предыдущее напоминание):
// таймер в памяти не переживает перезапуск пода, а очередь вне базы не
// попадает в транзакцию — появлялось бы окно «тревога есть, напоминание
// не запланировано». Повтор управляется временем, а не потоком
// показаний: замолчавшее устройство продолжает напоминать о своей
// тревоге о потере связи.
package repeat

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	domainalerts "alveola/internal/monitoring/domain/alerts"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/jobs"
)

// Kind — тип задания river напоминания.
const Kind = "monitoring_alert_repeat"

// Args — задание напоминания (10c/11, RepeatJob). ExpectedRepeatIndex —
// номер повтора тревоги, при котором задание поставлено: если счётчик
// тревоги ушёл вперёд, задание устарело и отбрасывается.
type Args struct {
	AlertID             uuid.UUID `json:"alert_id"`
	TenantID            uuid.UUID `json:"tenant_id"`
	ExpectedRepeatIndex int32     `json:"expected_repeat_index"`
}

// Kind — тип задания river.
func (Args) Kind() string { return Kind }

// Queue — очередь заданий схемы rules (*jobs.Client): постановка и отмена
// в транзакции изменения тревоги.
type Queue interface {
	jobs.Enqueuer
	CancelByArg(ctx context.Context, tx pgx.Tx, kind, key, value string) (int, error)
}

// Scheduler ставит и отменяет напоминания в очереди rules (10c/11,
// Scheduler).
type Scheduler struct {
	jobs  Queue
	clock clock.Clock
}

// New собирает планировщик над клиентом очереди схемы rules.
func New(q Queue, clk clock.Clock) *Scheduler { return &Scheduler{jobs: q, clock: clk} }

// Schedule ставит следующее напоминание по тревоге a через after в
// транзакции tx (10c/09, transactionalFlow, шаг 4). after = 0 —
// напоминания отключены (10c/11, intervalRule: ноль — «не напоминать», а
// не «непрерывно»), задание не ставится. Очередь — critical: задержка
// напоминания видна пользователю. Уникальность по аргументам: повторная
// постановка того же номера повтора (повтор транзакции) второго задания
// не даёт.
func (s *Scheduler) Schedule(ctx context.Context, tx pgx.Tx, a domainalerts.Alert, after time.Duration) error {
	if after <= 0 {
		return nil
	}
	return s.jobs.Enqueue(ctx, tx, Args{AlertID: a.ID, TenantID: a.TenantID, ExpectedRepeatIndex: a.RepeatIndex},
		&jobs.InsertOpts{
			Queue:       jobs.QueueCritical,
			ScheduledAt: s.clock.Now().Add(after),
			UniqueOpts:  jobs.UniqueOpts{ByArgs: true},
		})
}

// Cancel отменяет запланированные напоминания по тревоге alertID в
// транзакции tx — подтверждения или закрытия (10c/11, cancelSemantics:
// «Подтверждение → отмена, закрытие → отмена»). Отмена избавляет от
// лишнего пробуждения задания, но механизмом корректности не является:
// задание, уже взятое в работу, проверяет состояние тревоги под
// блокировкой её строки (alerts.Service.Remind).
func (s *Scheduler) Cancel(ctx context.Context, tx pgx.Tx, alertID uuid.UUID) error {
	_, err := s.jobs.CancelByArg(ctx, tx, Kind, "alert_id", alertID.String())
	return err
}
