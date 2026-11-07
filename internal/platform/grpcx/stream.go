package grpcx

import (
	"context"
	"fmt"
	"runtime/debug"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/otel"
)

// Потоковые вызовы (R2.5.3, ExportHistory) проходят те же правила, что и
// унарные: паника — Internal, ошибка порта — статус, заголовок
// x-tenant-id обязателен.

// HandleSystem — Handle для метода, который контракт разрешает вызывать без
// x-tenant-id (WithoutTenant): организацию здесь и определяют, как в
// ResolveDevice. Сверять нечего.
func HandleSystem[In, Req, Resp, Out any](ctx context.Context, in In, dec func(In) (Req, error),
	call func(context.Context, Req) (Resp, error), enc func(Resp) Out) (Out, error) {
	var zero Out
	req, err := dec(in)
	if err != nil {
		return zero, err
	}
	resp, err := call(ctx, req)
	if err != nil {
		return zero, err
	}
	return enc(resp), nil
}

// InvokeSystem — Invoke без заголовка организации (пара HandleSystem).
func InvokeSystem[Req, In, Reply, Resp any](ctx context.Context, req Req, enc func(Req) In,
	call func(context.Context, In, ...grpc.CallOption) (Reply, error), dec func(Reply) (Resp, error)) (Resp, error) {
	var zero Resp
	reply, err := call(ctx, enc(req))
	if err != nil {
		return zero, err
	}
	return dec(reply)
}

// tenantStream — серверный поток с контекстом, в который положена
// организация заголовка.
type tenantStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s tenantStream) Context() context.Context { return s.ctx }

func (s *Server) recoverStream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.ErrorContext(ss.Context(), "паника обработчика gRPC", "method", info.FullMethod, "panic", fmt.Sprint(r),
				"stack", string(debug.Stack()))
			err = status.Error(codes.Internal, internalMessage)
		}
	}()
	return h(srv, ss)
}

func (s *Server) errorsStream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
	err := h(srv, ss)
	if err == nil {
		return nil
	}
	if k := apperr.KindOf(err); k == apperr.Internal || k == apperr.Unavailable {
		s.logger.ErrorContext(ss.Context(), "вызов gRPC завершился ошибкой", "method", info.FullMethod, "err", err)
	}
	return ToStatus(err)
}

func tenantStreamInterceptor(exempt map[string]bool) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
		if exempt[info.FullMethod] || strings.HasPrefix(info.FullMethod, healthPrefix) {
			return h(srv, ss)
		}
		md, _ := metadata.FromIncomingContext(ss.Context()) //nolint:errcheck // нет метаданных — пустой перечень
		vals := md.Get(TenantHeader)
		if len(vals) != 1 {
			return status.Error(codes.InvalidArgument, "ровно один заголовок x-tenant-id обязателен")
		}
		id, err := uuid.Parse(vals[0])
		if err != nil || id == uuid.Nil {
			return status.Error(codes.InvalidArgument, "x-tenant-id: не UUID")
		}
		ctx := context.WithValue(ss.Context(), tenantKey{}, id)
		return h(srv, tenantStream{ServerStream: ss, ctx: otel.WithTenantID(ctx, id)})
	}
}

// RecvError — ошибка чтения клиентского потока в виде ошибки порта (у
// потоков нет перехватчика portErrors: ошибка приходит из Recv).
func RecvError(err error) error { return FromStatus(err) }
