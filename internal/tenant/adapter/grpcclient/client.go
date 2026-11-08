// Package grpcclient — порт Tenant вызовами gRPC (R2.5.1, R2.5.6): весь
// порт модуля, включая заявки на выгрузку и удаление данных
// (port.DataRequests). Выделенный сервис объявляет свою узкую зависимость
// (ListMembers, GetTenant, GetPlanLimits, GetSite и т. д.), монолит и
// Gateway после выделения Tenant — порт целиком; клиент годится обоим.
// Методы без организации в заголовке (grpcin.SystemMethods) вызываются
// без x-tenant-id, остальные — от имени организации запроса.
package grpcclient

import (
	"fmt"

	"google.golang.org/grpc"

	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/adapter/grpcin"
	"alveola/internal/tenant/port"
)

var (
	_ grpcin.Tenants    = (*Client)(nil)
	_ port.Tenant       = (*Client)(nil)
	_ port.DataRequests = (*Client)(nil)
)

// Client — порт поверх соединения с Tenant.
type Client struct {
	rpc v1.TenantServiceClient
}

// New — клиент поверх готового соединения.
func New(conn grpc.ClientConnInterface) *Client { return &Client{rpc: v1.NewTenantServiceClient(conn)} }

// retryable — методы, которые клиент повторяет при обрыве: чтения и
// изменения, идемпотентные по построению, — подтверждение адреса
// владельца (вне PENDING_VERIFICATION ничего не меняет), блокировка (уже
// заблокированная не меняется), переход заявки (повтор того же
// состояния — без изменений) и удаление части данных шагом саги.
// Остальные изменения повторяет вызывающий с ключом идемпотентности
// (Gateway, планировщик): оборвавшийся после исполнения вызов выполнился
// бы дважды либо вернул бы конфликт вместо результата.
var retryable = []string{
	"GetTenant", "ListTenants", "GetEffectiveScope", "GetPlanLimits", "ListInvitations", "ListMembers",
	"GetSubscription", "GetUsageReport", "ListSites", "GetSite", "ListSiteRoles", "GetDataRequest",
	"ListDataRequests",
	"ConfirmOwnerEmail", "BlockTenant", "UpdateDataRequestStatus", "PurgeTenantData",
}

// Dial — соединение с Tenant и клиент поверх него; повторяются при обрыве
// только методы retryable.
func Dial(addr string, cfg config.GRPC) (*Client, func(), error) {
	conn, err := grpcx.Dial(addr, cfg, v1.TenantService_ServiceDesc.ServiceName, retryable...)
	if err != nil {
		return nil, nil, fmt.Errorf("соединение с Tenant: %w", err)
	}
	return New(conn), func() {
		_ = conn.Close() //nolint:errcheck // остановка процесса: вызовы завершены, ошибку некому обработать
	}, nil
}
