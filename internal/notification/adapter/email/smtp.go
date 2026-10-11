package email

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"

	"alveola/internal/notification/app/delivery"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
)

// sessionTimeout ограничивает один сеанс SMTP целиком — от соединения до
// QUIT. net/smtp контекст не принимает, поэтому предел задаётся сроком
// соединения. 30 секунд — с запасом к бюджету доставки во внешний канал
// (≤ 16 с, 10d README), но меньше паузы, после которой релей рвёт
// соединение сам.
const sessionTimeout = 30 * time.Second

// SMTPRelay — транспорт через SMTP-релей (10d/08, SMTPRelay): собственный
// релей в контуре РФ, адрес получателя не покидает периметр. Каждое
// письмо — отдельный сеанс: при потоке оповещений R0 (единицы в минуту)
// пул соединений не окупает своей сложности.
type SMTPRelay struct {
	cfg    config.SMTP
	host   string
	clock  clock.Clock
	dialer *net.Dialer
}

var _ Transport = (*SMTPRelay)(nil)

// NewSMTPRelay — транспорт по разделу конфигурации smtp.
func NewSMTPRelay(cfg config.SMTP, clk clock.Clock) (*SMTPRelay, error) {
	host, _, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		return nil, fmt.Errorf("email: smtp.addr: %w", err)
	}
	return &SMTPRelay{cfg: cfg, host: host, clock: clk, dialer: &net.Dialer{Timeout: 10 * time.Second}}, nil
}

// Send отправляет письмо m и возвращает его Message-ID. Ошибки — типа
// *delivery.SendError: код ответа релея (5xx — окончательный отказ) либо
// класс сетевой ошибки, без текста ответа, в котором бывает адрес.
func (r *SMTPRelay) Send(ctx context.Context, m Message) (string, error) {
	raw, err := r.compose(m)
	if err != nil {
		return "", &delivery.SendError{Reason: "формирование письма", Permanent: true, Err: err}
	}
	if err := r.session(ctx, m.To, raw); err != nil {
		return "", classify(err)
	}
	return m.Headers["Message-ID"], nil
}

// session — один сеанс SMTP: соединение, (STARTTLS), (AUTH), MAIL, RCPT,
// DATA, QUIT.
func (r *SMTPRelay) session(ctx context.Context, to string, raw []byte) (err error) {
	ctx, cancel := context.WithTimeout(ctx, sessionTimeout)
	defer cancel()

	tlsCfg := &tls.Config{ServerName: r.host, MinVersion: tls.VersionTLS12}
	var conn net.Conn
	if r.cfg.TLS == "tls" {
		conn, err = (&tls.Dialer{NetDialer: r.dialer, Config: tlsCfg}).DialContext(ctx, "tcp", r.cfg.Addr)
	} else {
		conn, err = r.dialer.DialContext(ctx, "tcp", r.cfg.Addr)
	}
	if err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return errors.Join(err, conn.Close())
		}
	}
	c, err := smtp.NewClient(conn, r.host)
	if err != nil {
		return errors.Join(err, conn.Close())
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, c.Close())
		}
	}()

	if err := c.Hello(helloName(r.cfg.From)); err != nil {
		return err
	}
	if r.cfg.TLS == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errNoStartTLS
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return err
		}
	}
	if r.cfg.Username != "" {
		// PlainAuth сам отказывается передавать пароль без TLS (кроме
		// соединения с localhost).
		if err := c.Auth(smtp.PlainAuth("", r.cfg.Username, r.cfg.Password.Reveal(), r.host)); err != nil {
			return err
		}
	}
	if err := c.Mail(r.cfg.From); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return errors.Join(err, w.Close())
	}
	if err := w.Close(); err != nil {
		return err
	}
	// Ответ на DATA получен — письмо принято релеем. Отказ QUIT его не
	// отменяет, и ошибка здесь дала бы повторную отправку того же письма.
	if qerr := c.Quit(); qerr != nil {
		// #nosec G104 -- соединение после принятого письма; сообщать некому.
		c.Close() //nolint:errcheck,gosec // соединение после принятого письма
	}
	return nil
}

var errNoStartTLS = errors.New("релей не поддерживает STARTTLS, а smtp.tls = starttls")

// compose собирает письмо по RFC 5322 и RFC 2045: тема — кодированное
// слово RFC 2047 (кириллица в заголовке недопустима как есть), текст —
// quoted-printable в UTF-8 (8BITMIME поддерживает не каждый релей).
func (r *SMTPRelay) compose(m Message) ([]byte, error) {
	headers := map[string]string{
		"From":                      r.cfg.From,
		"To":                        m.To,
		"Subject":                   mime.QEncoding.Encode("utf-8", m.Subject),
		"Date":                      r.clock.Now().Format(time.RFC1123Z),
		"MIME-Version":              "1.0",
		"Content-Type":              `text/plain; charset="utf-8"`,
		"Content-Transfer-Encoding": "quoted-printable",
		"Auto-Submitted":            "auto-generated", // RFC 3834: автоответчики не отвечают
	}
	for k, v := range m.Headers {
		headers[k] = v
	}
	names := make([]string, 0, len(headers))
	for k, v := range headers {
		// Перевод строки в значении — внедрение заголовков.
		if strings.ContainsAny(v, "\r\n") {
			return nil, fmt.Errorf("заголовок %s содержит перевод строки", k)
		}
		names = append(names, k)
	}
	slices.Sort(names)

	var buf bytes.Buffer
	for _, k := range names {
		buf.WriteString(k + ": " + headers[k] + "\r\n")
	}
	buf.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&buf)
	body := strings.ReplaceAll(strings.ReplaceAll(m.TextBody, "\r\n", "\n"), "\n", "\r\n")
	if _, err := qp.Write([]byte(body)); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// helloName — имя в EHLO: домен отправителя (у процесса в поде нет
// осмысленного имени хоста, а «localhost» часть релеев отвергает).
func helloName(from string) string {
	if _, domain, ok := strings.Cut(from, "@"); ok && domain != "" {
		return domain
	}
	return "localhost"
}

// classify переводит ошибку сеанса в SendError: ответ релея 5xx —
// окончательный отказ (RFC 5321, раздел 4.2.1), 4xx и сетевые ошибки —
// транзиентный.
func classify(err error) error {
	var tp *textproto.Error
	if errors.As(err, &tp) {
		return &delivery.SendError{Reason: "SMTP " + strconv.Itoa(tp.Code), Permanent: tp.Code >= 500, Err: err}
	}
	if errors.Is(err, errNoStartTLS) {
		return &delivery.SendError{Reason: "SMTP без STARTTLS", Err: err}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &delivery.SendError{Reason: "таймаут соединения с релеем", Err: err}
	}
	return &delivery.SendError{Reason: "соединение с релеем", Err: err}
}
