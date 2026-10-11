package httpx

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"alveola/internal/platform/config"
)

// idleTimeout закрывает простаивающие соединения keep-alive. Без него
// net/http берёт ReadTimeout, а он не задан (длинные загрузки), и
// простаивающее соединение жило бы вечно.
const idleTimeout = 2 * time.Minute

// Server — слушатель HTTP с корректной остановкой (graceful shutdown):
// по отмене контекста новые соединения не принимаются, а запросы в
// полёте завершаются в пределах http.shutdown_timeout
// (13a-technology-stack.md, раздел 3.1, правило 2).
type Server struct {
	name            string
	srv             *http.Server
	shutdownTimeout time.Duration
	logger          *slog.Logger

	// tls — конфигурация TLS слушателя (WithTLS); nil — HTTP без TLS.
	tls *tls.Config
	// wrap — обёртка принятого слушателя до TLS (WithListener).
	wrap func(net.Listener) net.Listener

	mu        sync.Mutex
	addr      string
	listening chan struct{}
}

// ServerOption — необязательная настройка слушателя.
type ServerOption func(*Server)

// WithTLS — слушатель TLS с конфигурацией cfg: сертификат сервера и
// проверку сертификата клиента задаёт cfg (точка входа устройств с
// взаимной аутентификацией, R1.1.2). Остальные слушатели TLS не
// терминируют: его снимает Ingress-контроллер.
func WithTLS(cfg *tls.Config) ServerOption { return func(s *Server) { s.tls = cfg } }

// WithListener — обёртка принятого TCP-слушателя до TLS: протокол PROXY
// балансировщика, пропускающего TLS без терминации (R1.1.2).
func WithListener(wrap func(net.Listener) net.Listener) ServerOption {
	return func(s *Server) { s.wrap = wrap }
}

// NewServer создаёт слушатель name на addr с таймаутами из cfg.
func NewServer(name, addr string, h http.Handler, cfg config.HTTP, logger *slog.Logger, opts ...ServerOption) *Server {
	s := &Server{
		name: name,
		srv: &http.Server{
			Addr:    addr,
			Handler: h,
			// ReadHeaderTimeout обязателен (gosec G112, Slowloris).
			ReadHeaderTimeout: cfg.ReadHeaderTimeout,
			WriteTimeout:      cfg.WriteTimeout,
			IdleTimeout:       idleTimeout,
			// Внутренние ошибки net/http (обрыв TLS, ошибка разбора
			// заголовков) — в общий журнал, а не в stderr.
			ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
		},
		shutdownTimeout: cfg.ShutdownTimeout,
		logger:          logger.With("listener", name),
		listening:       make(chan struct{}),
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Serve принимает соединения до отмены ctx, затем корректно
// останавливается. Возвращает nil после корректной остановки; ошибку —
// если слушатель не открылся, упал или запросы не завершились за
// shutdown_timeout (тогда оставшиеся соединения закрываются).
func (s *Server) Serve(ctx context.Context) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.srv.Addr)
	if err != nil {
		return fmt.Errorf("слушатель %s (%s): %w", s.name, s.srv.Addr, err)
	}
	// Порядок обёрток: TCP → протокол PROXY (заголовок идёт первым в
	// соединении) → TLS. Рукопожатие TLS выполняется при первом чтении
	// запроса и ограничено тем же ReadHeaderTimeout.
	if s.wrap != nil {
		ln = s.wrap(ln)
	}
	if s.tls != nil {
		ln = tls.NewListener(ln, s.tls)
	}

	// Контекст запросов не наследует отмену ctx. Иначе по SIGTERM каждый
	// запрос в полёте получил бы отменённый контекст и завершился ошибкой
	// на ближайшем обращении к базе — ровно та потеря, от которой
	// защищает корректная остановка. Значения контекста сохраняются.
	base := context.WithoutCancel(ctx)
	s.srv.BaseContext = func(net.Listener) context.Context { return base }

	s.mu.Lock()
	s.addr = ln.Addr().String()
	close(s.listening)
	s.mu.Unlock()
	s.logger.InfoContext(ctx, "слушатель HTTP запущен", "addr", s.Addr())

	served := make(chan error, 1)
	go func() { served <- s.srv.Serve(ln) }()

	select {
	case err := <-served:
		// Serve вернулся до остановки — это отказ, а не штатный выход.
		return fmt.Errorf("слушатель %s: %w", s.name, err)
	case <-ctx.Done():
	}

	s.logger.InfoContext(ctx, "остановка слушателя HTTP: ждём запросы в полёте",
		"timeout", s.shutdownTimeout.String())
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.shutdownTimeout)
	defer cancel()
	if err := s.srv.Shutdown(sctx); err != nil {
		// Срок истёк: оставшиеся соединения закрываются принудительно,
		// и об этом нужно знать — запросы потеряны.
		return fmt.Errorf("остановка слушателя %s: %w", s.name, errors.Join(err, s.srv.Close()))
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("слушатель %s: %w", s.name, err)
	}
	s.logger.InfoContext(ctx, "слушатель HTTP остановлен")
	return nil
}

// Addr — фактический адрес слушателя (с портом, выбранным ОС для :0);
// пустая строка до начала прослушивания.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// Listening закрывается, когда слушатель открыт (тесты ждут его, чтобы
// не опрашивать порт).
func (s *Server) Listening() <-chan struct{} { return s.listening }
