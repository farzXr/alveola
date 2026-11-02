package grpcx

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/otel"
)

// TenantHeader — заголовок организации вызова: обязателен для методов
// контрактов, кроме перечисленных в их .proto.
const TenantHeader = "x-tenant-id"

type tenantKey struct{}

// WithTenant — исходящий вызов от имени организации id (заголовок
// x-tenant-id; адаптер grpcclient берёт его из запроса порта).
func WithTenant(ctx context.Context, id uuid.UUID) context.Context {
	return metadata.AppendToOutgoingContext(ctx, TenantHeader, id.String())
}

// TenantOf — организация входящего вызова; uuid.Nil — метод без заголовка.
func TenantOf(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(tenantKey{}).(uuid.UUID) //nolint:errcheck // нет значения — uuid.Nil
	return id
}

// CheckTenant сверяет организацию тела запроса с заголовком. Заголовок
// читают прокси и журналы, а тело — модуль: их расхождение значило бы,
// что политика и журнал видели одну организацию, а данные меняются в
// другой.
func CheckTenant(ctx context.Context, body uuid.UUID) error {
	if h := TenantOf(ctx); h != uuid.Nil && h == body {
		return nil
	}
	return apperr.New(apperr.Forbidden, "организация заголовка x-tenant-id не совпадает с телом запроса")
}

// tenantInterceptor проверяет заголовок: exempt — полные имена методов,
// которые контракт разрешает вызывать без него; сервис здоровья зовут
// балансировщик и kubelet, организации у них нет.
func tenantInterceptor(exempt map[string]bool) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		if exempt[info.FullMethod] || strings.HasPrefix(info.FullMethod, healthPrefix) {
			return h(ctx, req)
		}
		md, _ := metadata.FromIncomingContext(ctx) //nolint:errcheck // нет метаданных — пустой перечень
		vals := md.Get(TenantHeader)
		if len(vals) != 1 {
			return nil, status.Error(codes.InvalidArgument, "ровно один заголовок x-tenant-id обязателен")
		}
		id, err := uuid.Parse(vals[0])
		if err != nil || id == uuid.Nil {
			return nil, status.Error(codes.InvalidArgument, "x-tenant-id: не UUID")
		}
		ctx = context.WithValue(ctx, tenantKey{}, id)
		return h(otel.WithTenantID(ctx, id), req)
	}
}
