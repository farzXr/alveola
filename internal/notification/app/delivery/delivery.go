// Package delivery — доставка оповещения о тревоге (C4 L4
// 10d/06-priority-enqueuer.puml, 10d/07-delivery-workers.puml,
// 10d/11-retry-dlx-handler.puml, 10d/12-delivery-log-writer.puml: порты
// журнала, очереди и отправителя объявлены здесь, в пакете-потребителе).
//
// Путь R0.8.2 — таблица-очередь через outbox (16-roadmap-backlog.md,
// раздел 2.1: на R0–R1 «таблица-очередь + outbox, приоритет
// сортировкой», RabbitMQ — R2, решение Р-12):
//
//  1. обработчик события тревоги (DispatchAlert) в ОДНОЙ транзакции
//     создаёт запись журнала QUEUED и ставит задание river в очередь схемы
//     notifications — запись и задание появляются вместе или не
//     появляются вовсе, как событие в исходящей таблице;
//  2. исполнитель задания (Deliver) отправляет сообщение и отмечает
//     результат в журнале; транзиентный отказ — повтор с отсрочкой по
//     лестнице 1 → 5 → 15 с, исчерпанные попытки — FAILED.
//
// Срочность — выбор очереди и приоритет: критическая тревога — очередь
// critical со своим пулом исполнителей (Р-12: критическое не ждёт за
// тысячей обычных), внутри очереди задания выбираются по приоритету
// (river: ORDER BY priority, scheduled_at) — предупреждение раньше
// информационного.
//
// Адресат R0.8.2 — по-прежнему адрес из конфигурации скелета
// (smtp.alert_recipient); отбор адресатов по участникам и их каналам —
// R0.8.3.
package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/notification/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/pg"
)

// Deliveries — журнал доставки (10d/12: LogWriter и хранилище
// идемпотентности IdempotencyStore 10d/01 в одной таблице — запись
// журнала по паре (тревога, номер повтора) и есть отметка «оповещение
// поставлено»). Методы работают в транзакции вызывающего с контекстом
// организации.
type Deliveries interface {
	// ForDispatch — записи журнала по ключу идемпотентности.
	ForDispatch(ctx context.Context, tx pgx.Tx, key domain.DispatchKey) ([]domain.Delivery, error)
	// Get — запись по delivery_id; domain.ErrDeliveryNotFound.
	Get(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Delivery, error)
	// Record сохраняет запись: вставка новой либо обновление по
	// delivery_id.
	Record(ctx context.Context, tx pgx.Tx, d domain.Delivery) error
}

// Task — задание отправки одного оповещения одному адресату.
type Task struct {
	// DeliveryID — запись журнала; из него отправитель выводит
	// идентификатор сообщения, одинаковый при повторной отправке.
	DeliveryID uuid.UUID
	// To — адрес получателя.
	To    string
	Alert domain.AlertRef
}

// Receipt — квитанция релея (провайдера) о принятом сообщении.
type Receipt struct {
	// ProviderMessageID — идентификатор сообщения у провайдера (у SMTP —
	// Message-ID письма).
	ProviderMessageID string
}

// Sender — канал доставки (10d/08: email-адаптер реализует delivery.Sender).
type Sender interface {
	Send(ctx context.Context, t Task) (Receipt, error)
}

// SendError — отказ отправки с причиной для журнала. Причина не содержит
// персональных данных: ответ релея нередко повторяет адрес получателя,
// поэтому в журнал идёт код ответа или класс ошибки, а не текст.
type SendError struct {
	// Reason — причина для failure_reason журнала («SMTP 550»).
	Reason string
	// Permanent — повтор не поможет (адрес отвергнут, 5xx SMTP): запись
	// становится окончательной, задание не повторяется.
	Permanent bool
	Err       error
}

func (e *SendError) Error() string { return e.Reason + ": " + e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }

// Kind — тип задания river доставки.
const Kind = "notification_delivery"

// Args — задание доставки одной записи журнала (очередь river схемы
// notifications). Персональных данных в аргументах нет — таблица
// river_job вне RLS: адрес адресата исполнитель получает сам (R0.8.2 —
// конфигурация, с R0.8.3 — контактный канал записи), а снимок тревоги —
// те же сведения, что в событии alerts.events.
type Args struct {
	DeliveryID uuid.UUID `json:"delivery_id"`
	TenantID   uuid.UUID `json:"tenant_id"`
	// AlertID — тревога записи: по нему отменяются незавершённые доставки
	// подтверждённой тревоги (R0.8.4, jobs.Client.CancelByArg).
	AlertID uuid.UUID     `json:"alert_id"`
	Alert   AlertSnapshot `json:"alert"`
}

// Kind — тип задания river.
func (Args) Kind() string { return Kind }

// AlertSnapshot — снимок тревоги для сообщения: поля AlertTriggered без
// организации и тревоги (они — в Args).
type AlertSnapshot struct {
	DeviceID uuid.UUID `json:"device_id"`
	// SiteID — uuid.Nil — устройство нераспределено.
	SiteID      uuid.UUID `json:"site_id"`
	Kind        string    `json:"kind"`
	Severity    string    `json:"severity"`
	Metric      string    `json:"metric"`
	Value       float64   `json:"value"`
	Threshold   float64   `json:"threshold"`
	TriggeredAt time.Time `json:"triggered_at"`
	RepeatIndex int32     `json:"repeat_index"`
}

// SnapshotOf — снимок тревоги a.
func SnapshotOf(a domain.AlertRef) AlertSnapshot {
	return AlertSnapshot{DeviceID: a.DeviceID, SiteID: a.SiteID, Kind: string(a.Kind), Severity: string(a.Severity),
		Metric: string(a.Metric), Value: a.Value, Threshold: a.Threshold, TriggeredAt: a.TriggeredAt.UTC(),
		RepeatIndex: a.RepeatIndex}
}

// Ref — тревога задания a.
func (a Args) Ref() domain.AlertRef {
	s := a.Alert
	return domain.AlertRef{AlertID: a.AlertID, TenantID: a.TenantID, DeviceID: s.DeviceID, SiteID: s.SiteID,
		Kind: domain.AlertKind(s.Kind), Severity: domain.Severity(s.Severity), Metric: domain.Metric(s.Metric),
		Value: s.Value, Threshold: s.Threshold, TriggeredAt: s.TriggeredAt, RepeatIndex: s.RepeatIndex}
}

// Приоритеты river: 1 — наивысший (river выбирает задания очереди в
// порядке priority, scheduled_at, id).
const (
	priorityCritical = 1
	priorityWarning  = 2
	priorityInfo     = 3
)

// Placement — очередь, приоритет и предел попыток задания тревоги с
// критичностью s (10d/06, twoQueuesRule; 10d/11, budgetRule):
//
//   - CRITICAL — очередь critical, приоритет 1, три попытки: первая и
//     повторы через 1 и 5 с; третья ступень лестницы (15 с) вывела бы
//     доставку за бюджет 16 с после очереди (NFR-PERF-2);
//   - WARNING — очередь default, приоритет 2, четыре попытки (1, 5, 15 с);
//   - INFO и неизвестная более новой схеме — default, приоритет 3, четыре
//     попытки.
func Placement(s domain.Severity) jobs.InsertOpts {
	switch s {
	case domain.SeverityCritical:
		return jobs.InsertOpts{Queue: jobs.QueueCritical, Priority: priorityCritical, MaxAttempts: 3}
	case domain.SeverityWarning:
		return jobs.InsertOpts{Queue: jobs.QueueDefault, Priority: priorityWarning, MaxAttempts: 4}
	case domain.SeverityInfo:
		return jobs.InsertOpts{Queue: jobs.QueueDefault, Priority: priorityInfo, MaxAttempts: 4}
	default:
		return jobs.InsertOpts{Queue: jobs.QueueDefault, Priority: priorityInfo, MaxAttempts: 4}
	}
}

// RetryLadder — паузы перед повторами (10d/11, Policy.Ladder): 1, 5,
// 15 с. Ступень — по номеру неудавшейся попытки; дальше последней
// ступени пауза не растёт.
var RetryLadder = []time.Duration{time.Second, 5 * time.Second, 15 * time.Second}

// RetryDelay — пауза после неудавшейся попытки attempt (с 1) по лестнице
// ladder со случайной добавкой до 20 % ступени (10d/11, Policy.Jitter):
// тысяча заданий, отказавших одновременно при отказе релея, не вернётся
// одновременно и не уронит его снова. r — источник случайности, [0, 1).
func RetryDelay(attempt int, ladder []time.Duration, r float64) time.Duration {
	if len(ladder) == 0 {
		return 0
	}
	step := ladder[min(max(attempt, 1), len(ladder))-1]
	return step + time.Duration(float64(step)*0.2*r)
}

// Queue — постановка задания в транзакции (*jobs.Client).
type Queue interface {
	Enqueue(ctx context.Context, tx pgx.Tx, args jobs.JobArgs, opts *jobs.InsertOpts) error
}

// Deps — зависимости Service.
type Deps struct {
	Pool       *pg.Pool
	Deliveries Deliveries
	Queue      Queue
	Email      Sender
	// Recipient — адрес получателя всех оповещений скелета
	// (smtp.alert_recipient); с R0.8.3 адресатов отбирает Recipient
	// Selector, и поле уходит.
	Recipient string
	Clock     clock.Clock
	Logger    *slog.Logger
}

// Service — доставка оповещений о тревогах.
type Service struct {
	d Deps
}

// New собирает сервис.
func New(d Deps) *Service { return &Service{d: d} }

// DispatchAlert ставит в очередь оповещение о тревоге a: запись журнала
// QUEUED и задание доставки — в одной транзакции (outbox: запись есть —
// задание есть).
//
// Идемпотентна по паре (alert_id, repeat_index): запись журнала этого
// адресата означает, что оповещение уже поставлено (и, возможно,
// доставлено), и повторная доставка события второго задания не даёт
// (10d/01, DispatchKey).
func (s *Service) DispatchAlert(ctx context.Context, a domain.AlertRef) error {
	masked := domain.MaskEmail(s.d.Recipient)
	opts := Placement(a.Severity)
	err := s.d.Pool.InTenantTx(ctx, a.TenantID, func(tx pgx.Tx) error {
		existing, err := s.d.Deliveries.ForDispatch(ctx, tx, a.Key())
		if err != nil {
			return err
		}
		for _, e := range existing {
			if e.Channel == domain.ChannelEmail && e.UserID == uuid.Nil && e.AddressMasked == masked {
				return nil
			}
		}
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("notification: идентификатор доставки: %w", err)
		}
		if err := s.d.Deliveries.Record(ctx, tx, domain.NewAlertDelivery(id, a, domain.ChannelEmail, masked)); err != nil {
			return err
		}
		return s.d.Queue.Enqueue(ctx, tx, Args{DeliveryID: id, TenantID: a.TenantID, AlertID: a.AlertID,
			Alert: SnapshotOf(a)}, &opts)
	})
	if err != nil {
		return fmt.Errorf("notification: постановка доставки: %w", err)
	}
	return nil
}

// Deliver выполняет задание доставки args — попытку attempt из
// maxAttempts (исполнитель задания river, 10d/07).
//
// Запись журнала в окончательном состоянии (отправлено, подавлено,
// окончательный отказ) — задание повторное, сообщение не отправляется
// (10d/07, dedupRule: отметка по идентификатору задания). Порядок —
// «отправить, отметить»: SMTP в транзакцию PostgreSQL не входит, и отказ
// между отправкой и отметкой даёт повторную отправку — с тем же
// Message-ID (он выведен из delivery_id), по которому почтовые клиенты
// склеивают дубликаты. Выбрано «лучше второе сообщение, чем ни одного»
// (там же).
//
// Ошибка — транзиентный отказ при оставшихся попытках: river повторит
// задание по лестнице. Окончательный отказ (5xx) и транзиентный на
// последней попытке отмечаются FAILED, и метод возвращает nil.
func (s *Service) Deliver(ctx context.Context, args Args, attempt, maxAttempts int) error {
	var (
		d    domain.Delivery
		done bool
	)
	err := s.d.Pool.InTenantTx(ctx, args.TenantID, func(tx pgx.Tx) error {
		var err error
		d, err = s.d.Deliveries.Get(ctx, tx, args.DeliveryID)
		if errors.Is(err, domain.ErrDeliveryNotFound) {
			done = true
			return nil
		}
		if err != nil {
			return err
		}
		done = d.Status.Final()
		return nil
	})
	if err != nil {
		return fmt.Errorf("notification: журнал доставки: %w", err)
	}
	if done {
		return nil
	}

	alert := args.Ref()
	receipt, sendErr := s.d.Email.Send(ctx, Task{DeliveryID: d.ID, To: s.d.Recipient, Alert: alert})
	permanent, last := false, attempt >= maxAttempts
	if sendErr != nil {
		reason := "ошибка отправки"
		var se *SendError
		if errors.As(sendErr, &se) {
			reason, permanent = se.Reason, se.Permanent
		}
		d.AttemptFailed(reason, permanent || last)
	} else {
		d.Sent(s.d.Clock.Now(), receipt.ProviderMessageID)
	}
	if err := s.d.Pool.InTenantTx(ctx, args.TenantID, func(tx pgx.Tx) error {
		return s.d.Deliveries.Record(ctx, tx, d)
	}); err != nil {
		return errors.Join(sendErr, fmt.Errorf("notification: отметка доставки: %w", err))
	}

	attrs := []any{"alert_id", alert.AlertID, "delivery_id", d.ID, "repeat_index", alert.RepeatIndex,
		"attempt", attempt, "max_attempts", maxAttempts}
	switch {
	case sendErr == nil:
		s.d.Logger.InfoContext(ctx, "оповещение о тревоге отправлено", attrs...)
		return nil
	case permanent || last:
		s.d.Logger.ErrorContext(ctx, "оповещение о тревоге не доставлено: отказ окончательный или попытки исчерпаны",
			append(attrs, "reason", d.FailureReason)...)
		return nil
	default:
		return fmt.Errorf("notification: отправка оповещения: %w", sendErr)
	}
}

// Jitter — источник случайной добавки к паузе повтора: доля [0, 1).
// Отдельная функция — чтобы исполнитель задания не зависел от
// глобального генератора в тестах.
func Jitter() float64 {
	// #nosec G404 -- разброс паузы повтора, а не секрет: криптографический генератор не нужен.
	return rand.Float64()
}
