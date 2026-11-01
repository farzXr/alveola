package amqp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	amqp091 "github.com/rabbitmq/amqp091-go"
)

// Config — подключение к брокеру (раздел конфигурации rabbitmq).
type Config struct {
	// URL — amqps://узел:5671/<vhost> (amqp:// — только dev). Учётные
	// данные — Username и Password, а не часть адреса: адрес попадает в
	// журналы и сообщения об ошибках.
	URL      string
	Username string
	Password string
	// CAFile — CA сертификата брокера в PEM; пусто — системные корни.
	// Читается при каждом подключении: смена сертификата не требует
	// перезапуска процесса.
	CAFile string
	// Declare — объявлять топологию при подключении (dev, тесты). В
	// кластере её объявляет Messaging Topology Operator, а у пользователя
	// приложения нет прав configure.
	Declare bool
	// Name — имя соединения в интерфейсе брокера (alveola-<instance_id>).
	Name   string
	Logger *slog.Logger
}

// dialTimeout — предел установления TCP-соединения и рукопожатия AMQP.
const dialTimeout = 10 * time.Second

// Conn — соединение с брокером, которое переоткрывается по требованию:
// после отказа узла (закрытия соединения сервером) следующий запрос
// канала устанавливает новое соединение — в кластере через адрес
// Service, то есть к живому узлу. Каналы — у вызывающих: каждый
// обработчик следит за закрытием своего канала (NotifyClose) и просит
// новый.
type Conn struct {
	cfg  Config
	uri  amqp091.URI
	mu   sync.Mutex
	conn *amqp091.Connection
}

// NewConn проверяет адрес; соединение устанавливается при первом запросе
// канала, поэтому недоступный брокер не останавливает запуск процесса:
// задания ждут в исходящей очереди (Relay), потребители ждут брокер.
func NewConn(cfg Config) (*Conn, error) {
	uri, err := amqp091.ParseURI(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("amqp: адрес брокера: %w", err)
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Conn{cfg: cfg, uri: uri}, nil
}

// Channel — новый канал на живом соединении. Соединение (пере)открывается
// при необходимости; на новом соединении топология объявляется (Declare)
// до выдачи первого канала.
func (c *Conn) Channel(ctx context.Context) (*amqp091.Channel, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil || c.conn.IsClosed() {
		conn, err := c.dial(ctx)
		if err != nil {
			return nil, err
		}
		if err := c.prepare(conn); err != nil {
			_ = conn.Close() //nolint:errcheck // соединение отбрасывается из-за err
			return nil, err
		}
		c.conn = conn
		c.cfg.Logger.InfoContext(ctx, "соединение с RabbitMQ установлено", "host", c.uri.Host, "vhost", c.uri.Vhost)
		go c.watch(conn)
	}
	ch, err := c.conn.Channel()
	if err != nil {
		return nil, fmt.Errorf("amqp: канал: %w", err)
	}
	return ch, nil
}

// watch пишет в журнал закрытие соединения сервером (отказ узла,
// перезапуск): переподключение выполнит следующий запрос канала.
func (c *Conn) watch(conn *amqp091.Connection) {
	if err, ok := <-conn.NotifyClose(make(chan *amqp091.Error, 1)); ok && err != nil {
		c.cfg.Logger.Warn("соединение с RabbitMQ закрыто сервером", "host", c.uri.Host, "code", err.Code,
			"reason", err.Reason)
	}
}

func (c *Conn) dial(ctx context.Context) (*amqp091.Connection, error) {
	cfg := amqp091.Config{
		SASL:       []amqp091.Authentication{&amqp091.PlainAuth{Username: c.cfg.Username, Password: c.cfg.Password}},
		Vhost:      c.uri.Vhost,
		Heartbeat:  10 * time.Second,
		Locale:     "en_US",
		Properties: amqp091.Table{"connection_name": c.cfg.Name},
		Dial: func(network, addr string) (net.Conn, error) {
			d := net.Dialer{Timeout: dialTimeout}
			conn, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			// Предел рукопожатия AMQP (и TLS): без него недоступный
			// по протоколу узел держал бы запрос канала бесконечно.
			// После открытия соединения библиотека снимает предел.
			if err := conn.SetDeadline(time.Now().Add(dialTimeout)); err != nil {
				return nil, errors.Join(err, conn.Close())
			}
			return conn, nil
		},
	}
	if c.uri.Scheme == "amqps" {
		tc, err := c.tlsConfig()
		if err != nil {
			return nil, err
		}
		cfg.TLSClientConfig = tc
	}
	// Адрес без учётных данных: они — в SASL (Config.SASL имеет приоритет
	// над учётными данными адреса).
	conn, err := amqp091.DialConfig(c.cfg.URL, cfg)
	if err != nil {
		return nil, fmt.Errorf("amqp: подключение к %s: %w", c.uri.Host, err)
	}
	return conn, nil
}

// tlsConfig — проверка сертификата брокера по CA из CAFile (кластер:
// CA выпускающего центра cert-manager, deploy/staging/rabbitmq.yaml) и
// имени узла из адреса.
func (c *Conn) tlsConfig() (*tls.Config, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.uri.Host}
	if c.cfg.CAFile == "" {
		return tc, nil
	}
	pem, err := os.ReadFile(c.cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("amqp: CA брокера: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("amqp: CA брокера %s: нет сертификатов PEM", c.cfg.CAFile)
	}
	tc.RootCAs = pool
	return tc, nil
}

// prepare объявляет топологию на новом соединении (Declare). Без
// Declare топология не проверяется: пассивное объявление требует прав
// configure, которых у пользователя приложения нет, — отсутствие обменника
// видно по ошибке публикации (404 NOT_FOUND), привязки — по возврату
// публикации с флагом mandatory (ErrUnroutable), очереди — по отказу
// подписки потребителя; все три — в журнале с именем объекта.
func (c *Conn) prepare(conn *amqp091.Connection) error {
	if !c.cfg.Declare {
		return nil
	}
	ch, err := conn.Channel()
	if err != nil {
		return fmt.Errorf("amqp: канал объявления топологии: %w", err)
	}
	if err := Declare(ch); err != nil {
		return err
	}
	return ch.Close()
}

// Close закрывает соединение (остановка процесса).
func (c *Conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil || c.conn.IsClosed() {
		return nil
	}
	return c.conn.Close()
}
