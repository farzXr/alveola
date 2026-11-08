package grpcx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
)

// Параметры соединений. maxConnectionAge перераспределяет соединения
// после масштабирования там, где балансирует не waypoint, а сам клиент:
// HTTP/2 держит одно соединение часами, и новая реплика без этого
// простаивала бы.
const (
	maxConnectionAge      = 5 * time.Minute
	maxConnectionAgeGrace = 30 * time.Second
	keepaliveMinTime      = 10 * time.Second
)

// healthPrefix — служебный сервис проверки готовности: вызывает его не
// модуль, заголовка организации у него нет, и в метрики вызовов он не
// входит.
const healthPrefix = "/grpc.health.v1.Health/"

// Server — слушатель gRPC процесса. Жизненный цикл тот же, что у
// httpx.Server: Serve до отмены контекста, затем остановка с ожиданием
// вызовов в полёте.
type Server struct {
	cfg    config.GRPC
	logger *slog.Logger
	srv    *grpc.Server
	health *health.Server

	mu        sync.Mutex
	addr      string
	listening chan struct{}
}

// Option настраивает сервер.
type Option func(*options)

type options struct{ exempt map[string]bool }

// WithoutTenant — полные имена методов, которые контракт разрешает
// вызывать без x-tenant-id.
func WithoutTenant(methods ...string) Option {
	return func(o *options) {
		for _, m := range methods {
			o.exempt[m] = true
		}
	}
}

// NewServer собирает сервер; сервисы регистрируются до Serve методом
// Registrar. Порядок перехватчиков: сначала паника (отказ любого звена
// становится Internal), затем журнал и отображение ошибок, затем
// организация.
func NewServer(cfg config.GRPC, logger *slog.Logger, opts ...Option) *Server {
	o := options{exempt: map[string]bool{}}
	for _, opt := range opts {
		opt(&o)
	}
	s := &Server{cfg: cfg, logger: logger, health: health.NewServer(), listening: make(chan struct{})}
	s.srv = grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler(otelgrpc.WithFilter(notHealth))),
		grpc.ChainUnaryInterceptor(s.recoverer, s.errors, tenantInterceptor(o.exempt)),
		grpc.ChainStreamInterceptor(s.recoverStream, s.errorsStream, tenantStreamInterceptor(o.exempt)),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			MaxConnectionAge: maxConnectionAge, MaxConnectionAgeGrace: maxConnectionAgeGrace}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime: keepaliveMinTime, PermitWithoutStream: true}),
	)
	healthpb.RegisterHealthServer(s.srv, s.health)
	return s
}

func notHealth(info *stats.RPCTagInfo) bool {
	return !strings.HasPrefix(info.FullMethodName, healthPrefix)
}

// Registrar — регистратор сервисов контракта.
func (s *Server) Registrar() grpc.ServiceRegistrar { return s.srv }

// Addr — фактический адрес слушателя; пусто до начала прослушивания.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// Listening закрывается, когда слушатель открыт, а без grpc.addr — в
// начале Serve: ждать нечего.
func (s *Server) Listening() <-chan struct{} { return s.listening }

// Serve принимает вызовы до отмены ctx, затем снимает готовность и ждёт
// вызовы в полёте не дольше grpc.shutdown_timeout. Без grpc.addr слушатель
// выключен: Serve просто ждёт отмены.
func (s *Server) Serve(ctx context.Context) error {
	if s.cfg.Addr == "" {
		close(s.listening)
		<-ctx.Done()
		return nil
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("слушатель gRPC (%s): %w", s.cfg.Addr, err)
	}
	s.mu.Lock()
	s.addr = ln.Addr().String()
	close(s.listening)
	s.mu.Unlock()
	s.logger.InfoContext(ctx, "слушатель gRPC запущен", "addr", s.Addr())

	served := make(chan error, 1)
	go func() { served <- s.srv.Serve(ln) }()
	select {
	case err := <-served:
		return fmt.Errorf("слушатель gRPC: %w", err)
	case <-ctx.Done():
	}

	s.health.Shutdown()
	s.logger.InfoContext(ctx, "остановка слушателя gRPC: ждём вызовы в полёте",
		"timeout", s.cfg.ShutdownTimeout.String())
	stopped := make(chan struct{})
	go func() { s.srv.GracefulStop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(s.cfg.ShutdownTimeout):
		s.srv.Stop()
		<-stopped
		return errors.New("остановка слушателя gRPC: срок истёк, вызовы в полёте прерваны")
	}
	if err := <-served; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("слушатель gRPC: %w", err)
	}
	s.logger.InfoContext(ctx, "слушатель gRPC остановлен")
	return nil
}

// recoverer превращает панику обработчика в Internal: один дефектный вызов
// не роняет процесс с вызовами других организаций в полёте.
func (s *Server) recoverer(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (resp any, err error) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.ErrorContext(ctx, "паника обработчика gRPC", "method", info.FullMethod, "panic", fmt.Sprint(r),
				"stack", string(debug.Stack()))
			err = status.Error(codes.Internal, internalMessage)
		}
	}()
	return h(ctx, req)
}

// errors отображает ошибку порта в статус; причину Internal и Unavailable
// пишет в журнал здесь, потому что вызывающему она не уходит.
func (s *Server) errors(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
	resp, err := h(ctx, req)
	if err == nil {
		return resp, nil
	}
	if k := apperr.KindOf(err); k == apperr.Internal || k == apperr.Unavailable {
		s.logger.ErrorContext(ctx, "вызов gRPC завершился ошибкой", "method", info.FullMethod, "err", err)
	}
	return nil, ToStatus(err)
}
