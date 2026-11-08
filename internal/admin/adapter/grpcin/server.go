// Package grpcin — сервер alveola.admin.v1.PlatformAdminService поверх
// портов модуля admin (R2.5.6): журнал операторов (port.PlatformAdmin),
// журнал организации (port.ActivityLog), состояние платформы
// (port.PlatformHealth) и уничтожение ключей организации
// (port.KeyDestruction) — один сервис контракта, четыре интерфейса
// модуля. RecordScheduledRun метода порта не имеет и остаётся
// UNIMPLEMENTED: неизвестный вызывающий узнаёт об этом сразу, а не
// получает заглушку.
package grpcin

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/grpc"

	v1 "alveola/gen/alveola/admin/v1"
	"alveola/internal/admin/port"
	"alveola/internal/platform/grpcx"
)

// Deps — порты модуля; обязательны все: каждый обслуживает свою часть
// методов контракта.
type Deps struct {
	Admin    port.PlatformAdmin
	Activity port.ActivityLog
	Health   port.PlatformHealth
	Keys     port.KeyDestruction
}

// Server — реализация контракта поверх портов.
type Server struct {
	v1.UnimplementedPlatformAdminServiceServer

	d Deps
}

// New собирает сервер.
func New(d Deps) *Server { return &Server{d: d} }

// Register регистрирует сервер в общем gRPC-сервере процесса.
func (s *Server) Register(r grpc.ServiceRegistrar) { v1.RegisterPlatformAdminServiceServer(r, s) }

func method(name string) string {
	return "/" + v1.PlatformAdminService_ServiceDesc.ServiceName + "/" + name
}

// SystemMethods — методы без x-tenant-id (grpcx.WithoutTenant). Журнал
// операторов — сотрудник платформы вне организации: запись бывает уровня
// платформы (организации нет), завершение операции организации не несёт
// вовсе, чтение — поперёк организаций. Состояние платформы — вызов от
// средств наблюдаемости и сводка, одинаковая для всех
// (05-api-contracts-overview.md, раздел 3.2).
var SystemMethods = []string{
	method("RecordAdminAction"),
	method("BeginAdminAction"),
	method("CompleteAdminAction"),
	method("QueryAdminLog"),
	method("RecordPlatformAlert"),
	method("GetPlatformStatus"),
}

// ---- Журнал операторов ----

// RecordAdminAction — RPC. Поле idempotency_key порт не принимает
// (port.RecordAdminActionRequest).
func (s *Server) RecordAdminAction(ctx context.Context, in *v1.RecordAdminActionRequest) (*v1.RecordAdminActionResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.RecordAdminActionRequest) (port.RecordAdminActionRequest, error) {
		out := port.RecordAdminActionRequest{Actor: DecOperatorActor(in.GetActor()), Action: AdminActions.Port(in.GetAction()),
			TargetType: in.GetTargetType(), TargetID: in.GetTargetId(), ReasonCode: port.ReasonCode(in.GetReasonCode()),
			Outcome: Outcomes.Port(in.GetOutcome()), AfterState: DecState(in.GetAfterState()),
			ReasonDetail: in.GetReasonDetail()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, s.d.Admin.RecordAdminAction, func(r port.RecordAdminActionResponse) *v1.RecordAdminActionResponse {
		return &v1.RecordAdminActionResponse{AuditId: grpcx.IDString(r.AuditID)}
	})
}

// BeginAdminAction — RPC.
func (s *Server) BeginAdminAction(ctx context.Context, in *v1.BeginAdminActionRequest) (*v1.BeginAdminActionResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.BeginAdminActionRequest) (port.BeginAdminActionRequest, error) {
		out := port.BeginAdminActionRequest{Actor: DecOperatorActor(in.GetActor()), Action: AdminActions.Port(in.GetAction()),
			TargetType: in.GetTargetType(), TargetID: in.GetTargetId(), ReasonCode: port.ReasonCode(in.GetReasonCode()),
			BeforeState: DecState(in.GetBeforeState()), ReasonDetail: in.GetReasonDetail()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, s.d.Admin.BeginAdminAction, func(r port.BeginAdminActionResponse) *v1.BeginAdminActionResponse {
		return &v1.BeginAdminActionResponse{CorrelationId: grpcx.IDString(r.CorrelationID)}
	})
}

// CompleteAdminAction — RPC.
func (s *Server) CompleteAdminAction(ctx context.Context, in *v1.CompleteAdminActionRequest) (*v1.CompleteAdminActionResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.CompleteAdminActionRequest) (port.CompleteAdminActionRequest, error) {
		out := port.CompleteAdminActionRequest{Outcome: Outcomes.Port(in.GetOutcome()), FailureReason: in.GetFailureReason(),
			AfterState: DecState(in.GetAfterState())}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetCorrelationId(), Into: &out.CorrelationID})
		return out, err
	}, s.d.Admin.CompleteAdminAction, func(r port.CompleteAdminActionResponse) *v1.CompleteAdminActionResponse {
		return &v1.CompleteAdminActionResponse{AuditId: grpcx.IDString(r.AuditID)}
	})
}

// QueryAdminLog — RPC.
func (s *Server) QueryAdminLog(ctx context.Context, in *v1.QueryAdminLogRequest) (*v1.QueryAdminLogResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.QueryAdminLogRequest) (port.QueryAdminLogRequest, error) {
		out := port.QueryAdminLogRequest{Actions: AdminActions.PortAll(in.GetActions()), ActorID: in.GetActorId(),
			Page: DecPage(in.GetPage())}
		var err error
		if out.Range, err = DecRange(in.GetRange()); err != nil {
			return out, err
		}
		err = grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, s.d.Admin.QueryAdminLog, func(r port.QueryAdminLogResponse) *v1.QueryAdminLogResponse {
		out := &v1.QueryAdminLogResponse{Entries: make([]*v1.AdminLogEntry, 0, len(r.Entries)),
			Page: EncPageResponse(r.Page)}
		for i := range r.Entries {
			e := &r.Entries[i]
			out.Entries = append(out.Entries, &v1.AdminLogEntry{AuditId: grpcx.IDString(e.AuditID),
				TenantId: grpcx.IDString(e.TenantID), TenantName: e.TenantName, Actor: encOperatorActor(e.Actor),
				Action: AdminActions.Wire(e.Action), TargetType: e.TargetType, TargetId: e.TargetID,
				ReasonCode: string(e.ReasonCode), Phase: Phases.Wire(e.Phase),
				CorrelationId: grpcx.IDString(e.CorrelationID), Outcome: Outcomes.Wire(e.Outcome),
				OccurredAt: grpcx.Timestamp(e.OccurredAt)})
		}
		return out
	})
}

// ---- Ключи организации ----

// DestroyTenantKeys — RPC: шаг саги удаления данных организации и повтор
// журнала уничтожений — оба от имени организации, чьи ключи уничтожаются.
func (s *Server) DestroyTenantKeys(ctx context.Context, in *v1.DestroyTenantKeysRequest) (*v1.DestroyTenantKeysResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.DestroyTenantKeysRequest) (port.DestroyTenantKeysRequest, error) {
		typ, id := DecActor(in.GetActor())
		out := port.DestroyTenantKeysRequest{DestroyedBy: port.KeyDestroyer(typ), DestroyedByID: id,
			Reason: port.KeyDestructionReason(in.GetReasonCode())}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDataRequestId(), Into: &out.DataRequestID})
		return out, err
	}, func(r port.DestroyTenantKeysRequest) uuid.UUID { return r.TenantID }, s.d.Keys.DestroyTenantKeys,
		func(r port.DestroyTenantKeysResponse) *v1.DestroyTenantKeysResponse {
			return &v1.DestroyTenantKeysResponse{DestroyedVersions: r.DestroyedVersions, AuditId: grpcx.IDString(r.AuditID)}
		})
}
