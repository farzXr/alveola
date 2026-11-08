package grpcx

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"

	"alveola/internal/platform/config"
)

// Параметры соединения клиента: обрыв на отказавшем узле обнаруживается
// проверкой, а не исчерпанием повторов TCP (учение отказа узла, R2.1.2).
const (
	clientKeepaliveTime    = 30 * time.Second
	clientKeepaliveTimeout = 10 * time.Second
)

// Переподключение после отказа соединения. По умолчанию grpc-go ждёт
// 1 с ×1,6 до 120 с, а вызов без WaitForReady в этом окне сразу получает
// прежнюю ошибку («connection refused»), хотя сервис уже слушает: после
// перезапуска реплики клиенты отвечали бы 503 до двух минут (R2.5.5,
// TestServe_DevicesService). Потолок 2 с: восстановленный сервис виден
// вызывающему не позже чем через 2,4 с (с разбросом), это меньше срока
// вызова (grpc.call_timeout) и периода проб готовности. Цена — одна
// попытка соединения в 2 с от каждого клиента к лежащему сервису.
// Первая попытка через 100 мс, как у повтора методов. Попытка
// соединения длится до 5 с: рукопожатие через ztunnel укладывается в
// доли секунды, а зависшая попытка не держит переподключение 20 с.
//
// WaitForReady не включается: вызов к лежащему сервису должен быстро
// получить Unavailable (503 у Gateway), а не ждать срока вызова, копя
// запросы.
const (
	reconnectBase       = 100 * time.Millisecond
	reconnectMultiplier = 1.6
	reconnectJitter     = 0.2
	reconnectMax        = 2 * time.Second
	reconnectAttempt    = 5 * time.Second
)

// Повтор идемпотентных методов: перезапуск реплики и переключение сетки
// дают разовые Unavailable, которые не должны доходить до пользователя.
const (
	retryAttempts = 3
	retryInitial  = "0.1s"
	retryMax      = "1s"
	retryBackoff  = 2
)

// Dial — соединение с сервисом контракта service
// (alveola.notifications.v1.NotificationsService). Соединение ленивое:
// недоступный сервис не мешает подняться вызывающему, вызов получает
// Unavailable. Повторяются только методы retry (короткие имена, как в
// .proto): неидемпотентный вызов, оборвавшийся после исполнения,
// выполнился бы дважды. Шифрование — на сервисной сетке (grpcx, doc.go).
func Dial(addr string, cfg config.GRPC, service string, retry ...string) (*grpc.ClientConn, error) {
	sc, err := serviceConfig(service, retry)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithChainUnaryInterceptor(deadline(cfg.CallTimeout), portErrors),
		grpc.WithDefaultServiceConfig(sc),
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff: backoff.Config{BaseDelay: reconnectBase, Multiplier: reconnectMultiplier,
				Jitter: reconnectJitter, MaxDelay: reconnectMax},
			MinConnectTimeout: reconnectAttempt}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time: clientKeepaliveTime, Timeout: clientKeepaliveTimeout, PermitWithoutStream: true}),
	)
	if err != nil {
		return nil, fmt.Errorf("соединение gRPC %s: %w", addr, err)
	}
	return conn, nil
}

func serviceConfig(service string, retry []string) (string, error) {
	names := make([]map[string]string, 0, len(retry))
	for _, m := range retry {
		names = append(names, map[string]string{"service": service, "method": m})
	}
	cfg := map[string]any{}
	if len(names) > 0 {
		cfg["methodConfig"] = []map[string]any{{
			"name": names,
			"retryPolicy": map[string]any{
				"maxAttempts": retryAttempts, "initialBackoff": retryInitial, "maxBackoff": retryMax,
				"backoffMultiplier": retryBackoff, "retryableStatusCodes": []string{"UNAVAILABLE"},
			},
		}}
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("настройка клиента gRPC: %w", err)
	}
	return string(b), nil
}

// deadline задаёт срок вызову без срока контекста.
func deadline(d time.Duration) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if _, ok := ctx.Deadline(); !ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, d)
			defer cancel()
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

// portErrors возвращает вызывающему ошибку порта вместо статуса.
func portErrors(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	return FromStatus(invoker(ctx, method, req, reply, cc, opts...))
}
