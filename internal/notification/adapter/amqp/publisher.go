package amqp

import (
	"context"
	"errors"
	"fmt"

	amqp091 "github.com/rabbitmq/amqp091-go"
)

// Ошибки публикации.
var (
	// ErrNacked — брокер не принял сообщение (basic.nack): очередь
	// переполнена (x-overflow: reject-publish) или нет кворума.
	ErrNacked = errors.New("amqp: брокер отверг сообщение")
	// ErrUnroutable — сообщение вернулось без маршрута (basic.return по
	// флагу mandatory): нет привязки обменника к очереди.
	ErrUnroutable = errors.New("amqp: у сообщения нет маршрута")
)

// pubChannel — канал публикации в режиме подтверждений с подписками на
// возвраты. Используется одним вызовом Publish за раз: возврат на
// канале относится к единственному неподтверждённому сообщению.
type pubChannel struct {
	ch      *amqp091.Channel
	returns chan amqp091.Return
}

// Publisher публикует сообщения с подтверждением брокера (publisher
// confirms, решение Р-12): Publish возвращает nil только после basic.ack,
// то есть когда сообщение записано кворумом узлов очереди. Каналы —
// из пула размера size: публикации параллельны, а канал в каждый момент
// занят одной публикацией.
type Publisher struct {
	conn *Conn
	free chan *pubChannel
	// slots ограничивает число каналов: слот берётся перед получением
	// канала и возвращается вместе с ним (или при его отбрасывании).
	slots chan struct{}
}

// NewPublisher — публикатор на соединении conn с не более чем size
// каналами.
func NewPublisher(conn *Conn, size int) *Publisher {
	size = max(size, 1)
	p := &Publisher{conn: conn, free: make(chan *pubChannel, size), slots: make(chan struct{}, size)}
	for range size {
		p.slots <- struct{}{}
	}
	return p
}

// Publish публикует msg в обменник exchange с ключом key и ждёт
// подтверждения брокера. Ошибка — сообщение не принято или исход
// неизвестен (истёк ctx): вызывающий повторяет публикацию, а получатель
// отсеивает дубликат по MessageId (идентификатор записи журнала) и
// окончательному состоянию записи.
func (p *Publisher) Publish(ctx context.Context, exchange, key string, msg amqp091.Publishing) error {
	pc, err := p.acquire(ctx)
	if err != nil {
		return err
	}
	ok := false
	defer func() { p.release(pc, ok) }()

	dc, err := pc.ch.PublishWithDeferredConfirmWithContext(ctx, exchange, key, true, false, msg)
	if err != nil {
		return fmt.Errorf("amqp: публикация в %s: %w", exchange, err)
	}
	acked, err := dc.WaitContext(ctx)
	if err != nil {
		// Исход неизвестен: подтверждение может прийти позже — канал
		// отбрасывается, чтобы поздний возврат не приписать следующему
		// сообщению.
		return fmt.Errorf("amqp: подтверждение публикации в %s: %w", exchange, err)
	}
	// Брокер отправляет basic.return раньше basic.ack того же сообщения,
	// и библиотека кладёт возврат в буферизованный канал до обработки
	// подтверждения: после подтверждения возврат, если он был, уже здесь.
	var returned *amqp091.Return
	select {
	case r := <-pc.returns:
		returned = &r
	default:
	}
	ok = true
	switch {
	case returned != nil:
		return fmt.Errorf("%w: %s → %s (%d %s)", ErrUnroutable, exchange, key, returned.ReplyCode, returned.ReplyText)
	case !acked:
		return fmt.Errorf("%w: %s → %s", ErrNacked, exchange, key)
	default:
		return nil
	}
}

// acquire — свободный канал пула либо новый, если слот есть.
func (p *Publisher) acquire(ctx context.Context) (*pubChannel, error) {
	for {
		select {
		case pc := <-p.free:
			if !pc.ch.IsClosed() {
				return pc, nil
			}
			p.slots <- struct{}{}
		case <-p.slots:
			pc, err := p.open(ctx)
			if err != nil {
				p.slots <- struct{}{}
				return nil, err
			}
			return pc, nil
		case <-ctx.Done():
			return nil, fmt.Errorf("amqp: ожидание канала публикации: %w", ctx.Err())
		}
	}
}

func (p *Publisher) open(ctx context.Context) (*pubChannel, error) {
	ch, err := p.conn.Channel(ctx)
	if err != nil {
		return nil, err
	}
	if err := ch.Confirm(false); err != nil {
		return nil, errors.Join(fmt.Errorf("amqp: режим подтверждений: %w", err), ch.Close())
	}
	return &pubChannel{ch: ch, returns: ch.NotifyReturn(make(chan amqp091.Return, 1))}, nil
}

// release возвращает канал в пул; канал с неизвестным исходом публикации
// (ok = false) закрывается, а слот освобождается.
func (p *Publisher) release(pc *pubChannel, ok bool) {
	if ok && !pc.ch.IsClosed() {
		p.free <- pc
		return
	}
	_ = pc.ch.Close() //nolint:errcheck // канал отбрасывается; ошибка закрытия ничего не меняет
	p.slots <- struct{}{}
}
