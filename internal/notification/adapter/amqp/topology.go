package amqp

import (
	"fmt"
	"time"

	amqp091 "github.com/rabbitmq/amqp091-go"
)

// Имена объектов брокера (13a-technology-stack.md, раздел 4.2;
// 10d/06-priority-enqueuer.puml, QueueTopology; 10d/11, retryTopology).
// В кластере их объявляет Messaging Topology Operator по
// deploy/staging/rabbitmq-topology.yaml — состав и аргументы сверяет
// TestTopology_MatchesManifest.
const (
	// ExchangeWork — прямой обменник рабочих очередей: ключ маршрута —
	// имя пула (critical, default).
	ExchangeWork = "notifications"
	// ExchangeRetry — обменник лестницы повторов по заголовкам: очередь
	// ступени выбирает заголовок HeaderRetryStep, а ключ маршрута
	// сообщения (имя пула) сохраняется — по нему сообщение, отлежавшее
	// срок в очереди ступени, возвращается из неё в свою рабочую очередь.
	ExchangeRetry = "notifications.retry"
	// ExchangeDLQ — обменник очереди неразобранных (fanout).
	ExchangeDLQ = "notifications.dlq"

	// QueueCritical — рабочая очередь критических оповещений
	// (severity = CRITICAL) с выделенным пулом потребителей (решение
	// Р-12).
	QueueCritical = "notifications.critical"
	// QueueDefault — рабочая очередь остальных оповещений (WARNING, INFO).
	QueueDefault = "notifications.default"
	// QueueDLQ — очередь неразобранных: задания, которые потребитель не
	// довёл до окончательной записи журнала (разбор — оператор, плейбук
	// 13-runbook.md, 4.12).
	QueueDLQ = "notifications.dlq"

	// HeaderRetryStep — заголовок ступени лестницы повторов (1s, 5s, 15s).
	// Без префикса «x-»: обменник по заголовкам не сравнивает аргументы
	// привязки, начинающиеся с «x-», и такая привязка совпала бы с любым
	// сообщением — каждое попало бы во все три очереди ступеней.
	HeaderRetryStep = "alveola-retry-step"

	// DeliveryLimit — x-delivery-limit рабочих очередей: столько раз
	// брокер выдаёт сообщение повторно после разрыва канала без
	// подтверждения (обработчик упал, процесс убит), прежде чем
	// перенаправить его в очередь неразобранных (10d/11: страховка от
	// сообщения, роняющего потребителя). Возврат basic.nack с requeue
	// RabbitMQ 4.x в предел не засчитывает — потребитель его не применяет.
	DeliveryLimit = 5
)

// Пулы — имена рабочих очередей без префикса: ключи маршрута обменника
// ExchangeWork, метка queue показателей и имена очередей river
// (jobs.QueueCritical, jobs.QueueDefault) совпадают.
const (
	PoolCritical = "critical"
	PoolDefault  = "default"
)

// Step — ступень лестницы повторов: очередь с фиксированным сроком жизни
// сообщений, по истечении которого сообщение возвращается в свою рабочую
// очередь (13a, раздел 4.2: срок жизни сообщения вместо очереди — голова
// очереди задерживала бы всех за собой).
type Step struct {
	// Name — значение HeaderRetryStep (1s).
	Name string
	// Queue — очередь ступени (notifications.retry.1s).
	Queue string
	// TTL — x-message-ttl очереди.
	TTL time.Duration
}

// Ladder — ступени лестницы повторов: 1, 5, 15 с (delivery.RetryLadder;
// 10d/11, Policy.Ladder).
var Ladder = []Step{
	{Name: "1s", Queue: "notifications.retry.1s", TTL: time.Second},
	{Name: "5s", Queue: "notifications.retry.5s", TTL: 5 * time.Second},
	{Name: "15s", Queue: "notifications.retry.15s", TTL: 15 * time.Second},
}

// StepFor — ступень повтора после неудавшейся попытки attempt (с 1):
// первая неудача — первая ступень; дальше последней ступени пауза не
// растёт (как delivery.RetryDelay).
func StepFor(attempt int, ladder []Step) Step {
	return ladder[min(max(attempt, 1), len(ladder))-1]
}

// QueueOf — рабочая очередь пула (critical → notifications.critical).
func QueueOf(pool string) string { return ExchangeWork + "." + pool }

// Объявление объекта топологии. Аргументы — в точности те, что в
// манифесте Messaging Topology Operator: брокер отвергает повторное
// объявление очереди с другими аргументами (PRECONDITION_FAILED).
type (
	exchangeSpec struct {
		Name, Kind string
	}
	queueSpec struct {
		Name string
		Args amqp091.Table
	}
	bindingSpec struct {
		Exchange, Queue, Key string
		Args                 amqp091.Table
	}
)

// workQueueArgs — аргументы рабочей очереди (12-deployment-plan.md, раздел
// 3.3): кворумная; перенаправление в очередь неразобранных — «не менее
// одного раза» (по умолчанию кворумная очередь перенаправляет «не более
// одного раза» и теряет задание при отказе узла в этот момент), что
// требует x-overflow: reject-publish; предел выдач — DeliveryLimit.
func workQueueArgs() amqp091.Table {
	return amqp091.Table{
		amqp091.QueueTypeArg:     amqp091.QueueTypeQuorum,
		"x-dead-letter-exchange": ExchangeDLQ,
		"x-dead-letter-strategy": "at-least-once",
		amqp091.QueueOverflowArg: amqp091.QueueOverflowRejectPublish,
		"x-delivery-limit":       int64(DeliveryLimit),
	}
}

// retryQueueArgs — очередь ступени: срок жизни сообщения ttl, по
// истечении — обратно в обменник рабочих очередей с прежним ключом
// маршрута, «не менее одного раза».
func retryQueueArgs(ttl time.Duration) amqp091.Table {
	return amqp091.Table{
		amqp091.QueueTypeArg:       amqp091.QueueTypeQuorum,
		amqp091.QueueMessageTTLArg: ttl.Milliseconds(),
		"x-dead-letter-exchange":   ExchangeWork,
		"x-dead-letter-strategy":   "at-least-once",
		amqp091.QueueOverflowArg:   amqp091.QueueOverflowRejectPublish,
	}
}

func topology() ([]exchangeSpec, []queueSpec, []bindingSpec) {
	exchanges := []exchangeSpec{
		{ExchangeWork, amqp091.ExchangeDirect},
		{ExchangeRetry, amqp091.ExchangeHeaders},
		{ExchangeDLQ, amqp091.ExchangeFanout},
	}
	queues := []queueSpec{
		{QueueCritical, workQueueArgs()},
		{QueueDefault, workQueueArgs()},
		{QueueDLQ, amqp091.Table{amqp091.QueueTypeArg: amqp091.QueueTypeQuorum}},
	}
	bindings := []bindingSpec{
		{Exchange: ExchangeWork, Queue: QueueCritical, Key: PoolCritical},
		{Exchange: ExchangeWork, Queue: QueueDefault, Key: PoolDefault},
		{Exchange: ExchangeDLQ, Queue: QueueDLQ},
	}
	for _, s := range Ladder {
		queues = append(queues, queueSpec{s.Queue, retryQueueArgs(s.TTL)})
		bindings = append(bindings, bindingSpec{Exchange: ExchangeRetry, Queue: s.Queue,
			Args: amqp091.Table{"x-match": "all", HeaderRetryStep: s.Name}})
	}
	return exchanges, queues, bindings
}

// Declare объявляет топологию на канале ch (dev и тесты,
// rabbitmq.declare_topology): обменники и очереди долговечные, повторное
// объявление с теми же аргументами ничего не меняет. Нужны права
// configure; у пользователя приложения в кластере их нет.
func Declare(ch *amqp091.Channel) error {
	exchanges, queues, bindings := topology()
	for _, e := range exchanges {
		if err := ch.ExchangeDeclare(e.Name, e.Kind, true, false, false, false, nil); err != nil {
			return fmt.Errorf("amqp: обменник %s: %w", e.Name, err)
		}
	}
	for _, q := range queues {
		if _, err := ch.QueueDeclare(q.Name, true, false, false, false, q.Args); err != nil {
			return fmt.Errorf("amqp: очередь %s: %w", q.Name, err)
		}
	}
	for _, b := range bindings {
		if err := ch.QueueBind(b.Queue, b.Key, b.Exchange, false, b.Args); err != nil {
			return fmt.Errorf("amqp: привязка %s → %s: %w", b.Exchange, b.Queue, err)
		}
	}
	return nil
}
