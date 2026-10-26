package kafka

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
)

// checkSubscriptions проверяет до начала чтения, что у каждой подписки
// есть топик и права принципала на него и на группу. Отказ в правах —
// ошибка запуска: процесс не поднимается с подпиской, которая молча не
// читает. Недоступный брокер и ещё не созданный топик (оператор топиков
// применяет манифест параллельно с развёртыванием) — ожидание с
// повтором; при AutoCreateTopics (dev) недостающий топик создаётся.
func (b *Bus) checkSubscriptions(ctx context.Context, cs []*consumer) error {
	for _, c := range cs {
		adm := kadm.NewClient(c.cl)
		for attempt := 1; ; attempt++ {
			err := b.checkSubscription(ctx, adm, c)
			if err == nil {
				break
			}
			if authError(err) {
				return fmt.Errorf("msgbus/kafka: подписка %s (принципал %s): %w", c.sub.Consumer, c.principal, err)
			}
			if ctx.Err() != nil {
				return nil //nolint:nilerr // остановка до запуска — не ошибка, как у Run
			}
			b.logger.WarnContext(ctx, "шина Kafka: подписка не готова, повтор", "consumer", c.sub.Consumer,
				"topic", c.sub.Topic, "attempt", attempt, "err", err)
			t := time.NewTimer(min(b.backoff(attempt), checkMaxBackoff))
			select {
			case <-ctx.Done():
				t.Stop()
				return nil
			case <-t.C:
			}
		}
	}
	return nil
}

// checkMaxBackoff — предельная пауза между проверками подписки при
// запуске.
const checkMaxBackoff = 15 * time.Second

func (b *Bus) checkSubscription(ctx context.Context, adm *kadm.Client, c *consumer) error {
	topics, err := adm.ListTopics(ctx, c.sub.Topic)
	if err != nil {
		return err
	}
	td, ok := topics[c.sub.Topic]
	switch {
	case ok && td.Err == nil:
	case (!ok || errors.Is(td.Err, kerr.UnknownTopicOrPartition)) && b.opts.AutoCreateTopics:
		resp, err := adm.CreateTopic(ctx, -1, -1, nil, c.sub.Topic)
		if err == nil {
			err = resp.Err
		}
		if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
			return fmt.Errorf("создание топика %s: %w", c.sub.Topic, err)
		}
	case !ok:
		return fmt.Errorf("топик %s: %w", c.sub.Topic, kerr.UnknownTopicOrPartition)
	default:
		return fmt.Errorf("топик %s: %w", c.sub.Topic, td.Err)
	}
	if !c.group {
		return nil
	}
	groups, err := adm.DescribeGroups(ctx, c.sub.Consumer)
	if err != nil {
		return err
	}
	// Группы ещё нет (первый запуск) — не ошибка: её создаст присоединение.
	if g, ok := groups[c.sub.Consumer]; ok && g.Err != nil && !errors.Is(g.Err, kerr.GroupIDNotFound) {
		return fmt.Errorf("группа %s: %w", c.sub.Consumer, g.Err)
	}
	return nil
}

// warnPending предупреждает о незавершённых доставках внутрипроцессной
// шины: после переключения bus.driver с inproc на kafka их задания river
// выполняет только экземпляр с драйвером inproc (doc.go, «Переключение
// драйвера»).
func (b *Bus) warnPending(ctx context.Context) {
	var n int64
	err := b.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM platform.bus_deliveries WHERE status = 'PENDING'`).Scan(&n)
	})
	switch {
	case err != nil:
		b.logger.WarnContext(ctx, "шина Kafka: проверка незавершённых доставок inproc", "err", err)
	case n > 0:
		b.logger.WarnContext(ctx, "шина Kafka: остались незавершённые доставки внутрипроцессной шины; "+
			"их выполнит только экземпляр с bus.driver=inproc", "pending", n)
	}
}
