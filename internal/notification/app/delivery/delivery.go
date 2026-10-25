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
// Адресаты (R0.8.3) — активные участники организации, канал — адрес
// учётной записи (app/recipients); адрес расшифровывается в момент
// отправки (channels.Manager.Address).
//
// Push (R2.7.3; 10d/05, fallbackRule): оповещение ставится по одному
// push-каналу адресата — первому в порядке резидентности провайдеров;
// окончательный отказ по нему (провайдер отверг токен, попытки исчерпаны,
// канал отозван к моменту отправки) ставит новую запись журнала и
// задание на следующий подтверждённый push-канал того же адресата
// (Deliver, fallback). Отказ одного провайдера — не отказ канала push.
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

	"alveola/internal/notification/app/recipients"
	"alveola/internal/notification/domain"
	"alveola/internal/notification/domain/push"
	"alveola/internal/platform/authz"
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
	// AcceptSeq — SeqGuard (10d/01): true — событие тревоги с номером seq
	// новее обработанных и записано последним вместе с состоянием state;
	// false — повтор или переигранное старое (R0.8.4).
	AcceptSeq(ctx context.Context, tx pgx.Tx, alertID uuid.UUID, seq int64, state domain.AlertState) (bool, error)
	// Lock — запись по delivery_id под блокировкой строки (R0.8.4);
	// domain.ErrDeliveryNotFound.
	Lock(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Delivery, error)
	// SuppressQueued переводит неотправленные записи тревоги в SUPPRESSED
	// с причиной и возвращает их число (R0.8.4).
	SuppressQueued(ctx context.Context, tx pgx.Tx, alertID uuid.UUID, reason domain.SuppressionReason) (int, error)
}

// Task — задание отправки одного оповещения одному адресату.
type Task struct {
	// DeliveryID — запись журнала; из него отправитель выводит
	// идентификатор сообщения, одинаковый при повторной отправке.
	DeliveryID uuid.UUID
	// To — адрес получателя.
	To    string
	Alert domain.AlertRef
	// PushProvider — провайдер push канала записи (R2.7.3): по нему
	// диспетчер push выбирает адаптер (10d/10, Dispatcher); у остальных
	// каналов пуст.
	PushProvider domain.PushProvider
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
	// ChannelGone — адрес больше не существует (push-подписка отменена
	// браузером: 404/410 службы push, R0.8.6; токен приложения
	// недействителен по ответу RuStore Push или FCM, R2.7.3): канал
	// отзывается, чтобы следующие оповещения на него не ставились.
	ChannelGone bool
	Err         error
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
	// OfflineReason — R1.2.5; omitempty: задания, поставленные до выпуска,
	// разбираются как прежде.
	OfflineReason string `json:"offline_reason,omitempty"`
}

// SnapshotOf — снимок тревоги a.
func SnapshotOf(a domain.AlertRef) AlertSnapshot {
	return AlertSnapshot{DeviceID: a.DeviceID, SiteID: a.SiteID, Kind: string(a.Kind), Severity: string(a.Severity),
		Metric: string(a.Metric), Value: a.Value, Threshold: a.Threshold, TriggeredAt: a.TriggeredAt.UTC(),
		RepeatIndex: a.RepeatIndex, OfflineReason: string(a.OfflineReason)}
}

// Ref — тревога задания a.
func (a Args) Ref() domain.AlertRef {
	s := a.Alert
	return domain.AlertRef{AlertID: a.AlertID, TenantID: a.TenantID, DeviceID: s.DeviceID, SiteID: s.SiteID,
		Kind: domain.AlertKind(s.Kind), Severity: domain.Severity(s.Severity), Metric: domain.Metric(s.Metric),
		Value: s.Value, Threshold: s.Threshold, TriggeredAt: s.TriggeredAt, RepeatIndex: s.RepeatIndex,
		OfflineReason: domain.OfflineReason(s.OfflineReason)}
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

// Queue — постановка и отмена заданий в транзакции (*jobs.Client).
type Queue interface {
	Enqueue(ctx context.Context, tx pgx.Tx, args jobs.JobArgs, opts *jobs.InsertOpts) error
	// CancelByArg отменяет ещё не начатые задания типа kind с аргументом
	// key = value (R0.8.4: задания доставки подтверждённой тревоги).
	CancelByArg(ctx context.Context, tx pgx.Tx, kind, key, value string) (int, error)
}

// Recipients — отбор адресатов тревоги (*recipients.Selector; 10d/02).
type Recipients interface {
	Select(ctx context.Context, a domain.AlertRef) ([]recipients.Recipient, error)
}

// Addresses — адрес контактного канала в момент отправки
// (*channels.Manager): канал и адрес в открытом виде; у неподтверждённого
// и отозванного канала адрес пуст.
type Addresses interface {
	Address(ctx context.Context, tenantID, channelID uuid.UUID) (domain.ContactChannel, string, error)
	// RevokeGone отзывает канал, адреса которого больше нет (R0.8.6).
	RevokeGone(ctx context.Context, tenantID, channelID uuid.UUID) error
	// VerifiedChannels — подтверждённые каналы пользователя вида channel:
	// резерв доставки push (R2.7.3).
	VerifiedChannels(ctx context.Context, tenantID, userID uuid.UUID, channel domain.Channel) ([]domain.ContactChannel, error)
}

// Access — доступ получателя к устройству тревоги в момент отправки
// (authz.Authorizer.Check; R1.3.9).
type Access interface {
	Check(ctx context.Context, s authz.Subject, p authz.Permission, r authz.Resource) (bool, error)
}

// Deps — зависимости Service.
type Deps struct {
	Pool       *pg.Pool
	Deliveries Deliveries
	Queue      Queue
	Recipients Recipients
	Addresses  Addresses
	// Senders — адаптеры каналов (10d/07: «один интерфейс на email, SMS и
	// push»): EMAIL — email-адаптер; PUSH — диспетчер провайдеров push
	// (R0.8.6 — Web Push, R2.7.3 — RuStore Push и FCM).
	Senders map[domain.Channel]Sender
	// Access — проверка области действия получателя перед отправкой
	// (FR-58, R1.3.9); nil — без проверки.
	Access Access
	Clock  clock.Clock
	Logger *slog.Logger
}

// Service — доставка оповещений о тревогах.
type Service struct {
	d Deps
}

// New собирает сервис.
func New(d Deps) *Service { return &Service{d: d} }

// DispatchAlert ставит в очередь оповещение о тревоге a: адресаты — по
// участникам организации (Recipients), по записи журнала QUEUED и заданию
// доставки на каждый канал каждого адресата — в одной транзакции (outbox:
// запись есть — задание есть). Каналы, по которым оповещение подавлено
// окном «Не беспокоить» (R1.6.4), получают запись SUPPRESSED с причиной
// DND_WINDOW и без задания.
//
// Идемпотентна по паре (alert_id, repeat_index): запись журнала для того
// же пользователя и канала означает, что оповещение ему уже поставлено (и,
// возможно, доставлено), и повторная доставка события второго задания не
// даёт (10d/01, DispatchKey). Адресат, появившийся между повторами
// события (принял приглашение), получает своё оповещение.
//
// Ошибка — отказ отбора адресатов или хранилища: шина повторит событие.
// Адресатов нет (в организации ни одного активного участника) —
// предупреждение в журнал процесса и nil: повтор этого не изменит.
func (s *Service) DispatchAlert(ctx context.Context, a domain.AlertRef) error {
	rs, err := s.d.Recipients.Select(ctx, a)
	if err != nil {
		return fmt.Errorf("notification: отбор адресатов: %w", err)
	}
	if len(rs) == 0 {
		s.d.Logger.WarnContext(ctx, "у тревоги нет адресатов", "alert_id", a.AlertID, "repeat_index", a.RepeatIndex)
		return nil
	}
	opts := Placement(a.Severity)
	stale := false
	err = s.d.Pool.InTenantTx(ctx, a.TenantID, func(tx pgx.Tx) error {
		// SeqGuard (R0.8.4): «сработала», переигранная после
		// «подтверждена», оповещения не даёт.
		accepted, err := s.d.Deliveries.AcceptSeq(ctx, tx, a.AlertID, a.Seq, domain.AlertFiring)
		if err != nil || !accepted {
			stale = !accepted
			return err
		}
		existing, err := s.d.Deliveries.ForDispatch(ctx, tx, a.Key())
		if err != nil {
			return err
		}
		queued := make(map[[2]uuid.UUID]bool, len(existing))
		for _, e := range existing {
			queued[[2]uuid.UUID{e.UserID, e.ChannelID}] = true
		}
		for _, r := range rs {
			for _, c := range r.Channels {
				if queued[[2]uuid.UUID{r.UserID, c.ID}] {
					continue
				}
				id, err := uuid.NewV7()
				if err != nil {
					return fmt.Errorf("notification: идентификатор доставки: %w", err)
				}
				if err := s.d.Deliveries.Record(ctx, tx, domain.NewAlertDelivery(id, a, r.UserID, c)); err != nil {
					return err
				}
				if err := s.d.Queue.Enqueue(ctx, tx, Args{DeliveryID: id, TenantID: a.TenantID, AlertID: a.AlertID,
					Alert: SnapshotOf(a)}, &opts); err != nil {
					return err
				}
			}
			// Подавленные по правилу (окно «Не беспокоить», R1.6.4) —
			// запись журнала SUPPRESSED с причиной, без задания отправки.
			for _, c := range r.Suppressed {
				if queued[[2]uuid.UUID{r.UserID, c.ID}] {
					continue
				}
				id, err := uuid.NewV7()
				if err != nil {
					return fmt.Errorf("notification: идентификатор доставки: %w", err)
				}
				d := domain.NewAlertDelivery(id, a, r.UserID, c)
				d.Suppress(r.Reason)
				if err := s.d.Deliveries.Record(ctx, tx, d); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("notification: постановка доставки: %w", err)
	}
	if stale {
		s.d.Logger.InfoContext(ctx, "событие тревоги отброшено: номер не новее обработанного",
			"alert_id", a.AlertID, "seq", a.Seq, "repeat_index", a.RepeatIndex)
	}
	return nil
}

// CancelPending отменяет незавершённые доставки тревоги, подтверждённой
// или закрытой (10d/01, lifecyclePolicy: «ACKNOWLEDGED → CancelPending»,
// «RESOLVED → CancelPending»; FR-29, US-602). В одной транзакции:
// SeqGuard (устаревшее событие ничего не меняет), записи QUEUED тревоги —
// SUPPRESSED с причиной ALERT_ACKNOWLEDGED или ALERT_RESOLVED, ещё не
// начатые задания доставки — отменены (river). Выполняемая в этот момент
// попытка не прерывается: письмо, уже переданное релею, отозвать нельзя,
// и запись честно станет SENT.
//
// Напоминания отменяет не Notifications: их планирует и отменяет в
// транзакции подтверждения Monitoring & Rules (решение Р-3, R0.7.5);
// здесь — только доставки, уже стоящие в очереди.
func (s *Service) CancelPending(ctx context.Context, ref domain.AlertStateRef) error {
	reason, cancels := ref.State.CancelReason()
	var suppressed, cancelled int
	accepted := false
	err := s.d.Pool.InTenantTx(ctx, ref.TenantID, func(tx pgx.Tx) error {
		var err error
		accepted, err = s.d.Deliveries.AcceptSeq(ctx, tx, ref.AlertID, ref.Seq, ref.State)
		if err != nil || !accepted || !cancels {
			return err
		}
		if suppressed, err = s.d.Deliveries.SuppressQueued(ctx, tx, ref.AlertID, reason); err != nil {
			return err
		}
		cancelled, err = s.d.Queue.CancelByArg(ctx, tx, Kind, "alert_id", ref.AlertID.String())
		return err
	})
	if err != nil {
		return fmt.Errorf("notification: отмена доставок тревоги: %w", err)
	}
	if accepted && cancels {
		s.d.Logger.InfoContext(ctx, "незавершённые доставки тревоги отменены", "alert_id", ref.AlertID,
			"state", string(ref.State), "deliveries", suppressed, "jobs", cancelled)
	}
	return nil
}

// Result — итог попытки доставки: для метрики сквозной задержки
// (NFR-PERF-2) в исполнителе задания.
type Result struct {
	// Sent — сообщение принято провайдером в этой попытке.
	Sent    bool
	Channel domain.Channel
	Alert   domain.AlertRef
	// SentAt — момент приёма провайдером.
	SentAt time.Time
	// ProviderFailed — провайдер канала Channel отказал в этой попытке
	// (транзиентно или окончательно): исход попытки для оповещения
	// AL-NOTIF-CHANNEL (R1.7.3). Подавление и отказ до обращения к
	// провайдеру (адрес не расшифрован, канал не поддерживается) — не
	// отказ канала.
	ProviderFailed bool
	// FallbackTo — провайдер push, на которого переключена доставка после
	// окончательного отказа этой записи (R2.7.3); пусто — переключения
	// не было.
	FallbackTo domain.PushProvider
}

// Причины отказа без персональных данных (failure_reason журнала).
const (
	reasonNoChannel   = "нет контактного канала"
	reasonNoSender    = "канал не поддерживается"
	reasonAddress     = "адрес канала недоступен"
	reasonSendGeneric = "ошибка отправки"
)

// Deliver выполняет задание доставки args — попытку attempt из
// maxAttempts (исполнитель задания river, 10d/07).
//
// Запись журнала в окончательном состоянии (отправлено, подавлено,
// окончательный отказ) — задание повторное, сообщение не отправляется
// (10d/07, dedupRule: отметка по идентификатору задания). Адрес —
// расшифрованный адрес канала записи в момент отправки; канал отозван
// или не подтверждён — запись SUPPRESSED с причиной (CHANNEL_REVOKED,
// CHANNEL_NOT_VERIFIED), сообщение не отправляется. Порядок —
// «отправить, отметить»: SMTP в транзакцию PostgreSQL не входит, и отказ
// между отправкой и отметкой даёт повторную отправку — с тем же
// Message-ID (он выведен из delivery_id), по которому почтовые клиенты
// склеивают дубликаты. Выбрано «лучше второе сообщение, чем ни одного»
// (там же).
//
// Ошибка — транзиентный отказ при оставшихся попытках: river повторит
// задание по лестнице. Окончательный отказ (5xx) и транзиентный на
// последней попытке отмечаются FAILED, и метод возвращает nil.
func (s *Service) Deliver(ctx context.Context, args Args, attempt, maxAttempts int) (Result, error) {
	alert := args.Ref()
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
		return Result{}, fmt.Errorf("notification: журнал доставки: %w", err)
	}
	if done {
		return Result{}, nil
	}

	permanent, last := false, attempt >= maxAttempts
	providerFailed := false
	var sendErr error
	switch c, address, err := s.address(ctx, args.TenantID, d); {
	case err != nil:
		sendErr = err
		if se := (*SendError)(nil); !errors.As(err, &se) {
			sendErr = &SendError{Reason: reasonAddress, Err: err}
		}
	case c.Status == domain.StatusRevoked:
		d.Suppress(domain.SuppressedChannelRevoked)
	case c.Status != domain.StatusVerified:
		d.Suppress(domain.SuppressedChannelNotVerified)
	case !s.inScope(ctx, args.TenantID, d.UserID, alert):
		// Получатель потерял доступ к устройству тревоги между отбором и
		// отправкой (роль на площадке отозвана, устройство перенесено):
		// сообщение не отправляется, причина — в журнале (сверка
		// R0.10.6, G7-14).
		d.Suppress(domain.SuppressedOutOfScope)
	default:
		sender, ok := s.d.Senders[c.Channel]
		if !ok {
			sendErr = &SendError{Reason: reasonNoSender, Permanent: true, Err: fmt.Errorf("канал %s", c.Channel)}
			break
		}
		var receipt Receipt
		receipt, sendErr = sender.Send(ctx, Task{DeliveryID: d.ID, To: address, Alert: alert, PushProvider: c.PushProvider})
		if sendErr == nil {
			d.Sent(s.d.Clock.Now(), receipt.ProviderMessageID)
		}
		providerFailed = sendErr != nil
	}
	if sendErr != nil {
		reason := reasonSendGeneric
		var se *SendError
		if errors.As(sendErr, &se) {
			reason, permanent = se.Reason, se.Permanent
			if se.ChannelGone {
				// Отзыв — попутное действие: отказ здесь не меняет итога
				// попытки, а неотозванный канал отзовётся следующим отказом.
				if err := s.d.Addresses.RevokeGone(ctx, args.TenantID, d.ChannelID); err != nil {
					s.d.Logger.WarnContext(ctx, "канал с несуществующим адресом не отозван", "channel_id", d.ChannelID,
						"error", err)
				}
			}
		}
		d.AttemptFailed(reason, permanent || last)
	}
	// Резерв push (R2.7.3) — кандидаты читаются до транзакции отметки:
	// каналы читает менеджер каналов своей транзакцией. Отказ чтения
	// резерва не меняет итога попытки.
	var reserve []domain.ContactChannel
	if needsFallback(d) {
		var err error
		if reserve, err = s.d.Addresses.VerifiedChannels(ctx, args.TenantID, d.UserID, domain.ChannelPush); err != nil {
			s.d.Logger.WarnContext(ctx, "резерв доставки push не прочитан", "delivery_id", d.ID, "error", err)
		}
	}
	cancelled := false
	var fallbackTo domain.PushProvider
	if err := s.d.Pool.InTenantTx(ctx, args.TenantID, func(tx pgx.Tx) error {
		// Доставку отменили, пока шла попытка (тревога подтверждена,
		// R0.8.4): неудавшаяся попытка отмену не затирает и не повторяется;
		// принятое релеем сообщение отмечается SENT — так и было.
		cur, err := s.d.Deliveries.Lock(ctx, tx, d.ID)
		if err != nil {
			return err
		}
		if cur.Status == domain.StatusSuppressed && d.Status != domain.StatusSent {
			cancelled = true
			return nil
		}
		if err := s.d.Deliveries.Record(ctx, tx, d); err != nil {
			return err
		}
		fallbackTo, err = s.fallback(ctx, tx, args, d, reserve)
		return err
	}); err != nil {
		return Result{}, errors.Join(sendErr, fmt.Errorf("notification: отметка доставки: %w", err))
	}
	if cancelled {
		s.d.Logger.InfoContext(ctx, "доставка отменена во время попытки", "alert_id", alert.AlertID, "delivery_id", d.ID)
		return Result{}, nil
	}

	attrs := []any{"alert_id", alert.AlertID, "delivery_id", d.ID, "repeat_index", alert.RepeatIndex,
		"attempt", attempt, "max_attempts", maxAttempts, "channel", string(d.Channel)}
	if d.PushProvider != "" {
		attrs = append(attrs, "push_provider", string(d.PushProvider))
	}
	if fallbackTo != "" {
		s.d.Logger.InfoContext(ctx, "доставка push переключена на резервного провайдера",
			append(attrs, "fallback_provider", string(fallbackTo))...)
	}
	switch {
	case d.Status == domain.StatusSuppressed:
		s.d.Logger.InfoContext(ctx, "оповещение о тревоге подавлено",
			append(attrs, "suppression_reason", string(d.SuppressionReason))...)
		return Result{FallbackTo: fallbackTo}, nil
	case sendErr == nil:
		s.d.Logger.InfoContext(ctx, "оповещение о тревоге отправлено", attrs...)
		return Result{Sent: true, Channel: d.Channel, Alert: alert, SentAt: d.SentAt}, nil
	case permanent || last:
		s.d.Logger.ErrorContext(ctx, "оповещение о тревоге не доставлено: отказ окончательный или попытки исчерпаны",
			append(attrs, "reason", d.FailureReason)...)
		return Result{Channel: d.Channel, ProviderFailed: providerFailed, FallbackTo: fallbackTo}, nil
	default:
		return Result{Channel: d.Channel, ProviderFailed: providerFailed}, fmt.Errorf("notification: отправка оповещения: %w", sendErr)
	}
}

// needsFallback — запись d закончилась без доставки по причине канала, и
// доставку стоит переключить на следующий push-канал адресата (10d/05,
// fallbackRule): окончательный отказ провайдера (токен недействителен,
// попытки исчерпаны) либо канал к моменту отправки отозван или не
// подтверждён. Подавление по правилу (окно тишины, отмена тревоги, вне
// области действия) — не отказ: резерв не ставится.
func needsFallback(d domain.Delivery) bool {
	if d.Channel != domain.ChannelPush || d.UserID == uuid.Nil {
		return false
	}
	switch d.Status {
	case domain.StatusFailed:
		return true
	case domain.StatusSuppressed:
		return d.SuppressionReason == domain.SuppressedChannelRevoked ||
			d.SuppressionReason == domain.SuppressedChannelNotVerified
	case domain.StatusQueued, domain.StatusSent, domain.StatusDelivered:
		return false
	default:
		return false
	}
}

// fallback ставит в транзакции отметки tx запись журнала и задание на
// резервный push-канал адресата записи d (R2.7.3; TC-FR27a-01): первый из
// reserve в порядке резидентности, по которому этому оповещению (тревога
// и номер повтора) у адресата ещё не было записи. Возвращает провайдера
// резерва; пусто — резерва нет либо он уже поставлен (повтор задания).
func (s *Service) fallback(ctx context.Context, tx pgx.Tx, args Args, d domain.Delivery,
	reserve []domain.ContactChannel) (domain.PushProvider, error) {
	if !needsFallback(d) || len(reserve) == 0 {
		return "", nil
	}
	alert := args.Ref()
	existing, err := s.d.Deliveries.ForDispatch(ctx, tx, alert.Key())
	if err != nil {
		return "", err
	}
	tried := map[uuid.UUID]bool{d.ChannelID: true}
	for _, e := range existing {
		if e.UserID == d.UserID {
			tried[e.ChannelID] = true
		}
	}
	next, ok := push.Fallback(reserve, tried)
	if !ok {
		return "", nil
	}
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("notification: идентификатор доставки: %w", err)
	}
	if err := s.d.Deliveries.Record(ctx, tx, domain.NewAlertDelivery(id, alert, d.UserID, next)); err != nil {
		return "", err
	}
	opts := Placement(alert.Severity)
	if err := s.d.Queue.Enqueue(ctx, tx, Args{DeliveryID: id, TenantID: args.TenantID, AlertID: args.AlertID,
		Alert: args.Alert}, &opts); err != nil {
		return "", err
	}
	return next.PushProvider, nil
}

// inScope — получатель userID по-прежнему видит устройство тревоги a
// (device.view; FR-58). Отказ движка — да: получатель был в области
// действия при отборе (или отобран деградацией R-7), и отказ
// инфраструктуры не должен лишать его оповещения; ошибка — в журнал.
// Записи без пользователя и сервис без проверки — да.
func (s *Service) inScope(ctx context.Context, tenantID, userID uuid.UUID, a domain.AlertRef) bool {
	if s.d.Access == nil || userID == uuid.Nil {
		return true
	}
	ok, err := s.d.Access.Check(ctx, authz.Subject{TenantID: tenantID, UserID: userID}, authz.PermView,
		authz.Device(a.DeviceID))
	if err != nil {
		s.d.Logger.WarnContext(ctx, "область действия получателя не проверена: оповещение отправляется",
			"alert_id", a.AlertID, "error", err)
		return true
	}
	return ok
}

// address — канал записи d и его адрес. Записи без канала (скелет до
// R0.8.3) отправлять некуда — окончательный отказ; канал удалён — как
// отозванный.
func (s *Service) address(ctx context.Context, tenantID uuid.UUID, d domain.Delivery) (domain.ContactChannel, string, error) {
	if d.ChannelID == uuid.Nil {
		return domain.ContactChannel{Status: domain.StatusVerified}, "", &SendError{Reason: reasonNoChannel, Permanent: true,
			Err: errors.New("у записи журнала нет канала")}
	}
	c, address, err := s.d.Addresses.Address(ctx, tenantID, d.ChannelID)
	if errors.Is(err, domain.ErrChannelNotFound) {
		return domain.ContactChannel{Status: domain.StatusRevoked}, "", nil
	}
	return c, address, err
}

// Jitter — источник случайной добавки к паузе повтора: доля [0, 1).
// Отдельная функция — чтобы исполнитель задания не зависел от
// глобального генератора в тестах.
func Jitter() float64 {
	// #nosec G404 -- разброс паузы повтора, а не секрет: криптографический генератор не нужен.
	return rand.Float64()
}
