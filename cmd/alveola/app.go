package main

import (
	"context"
	"log/slog"

	"golang.org/x/sync/errgroup"

	adminbus "alveola/internal/admin/adapter/bus"
	devicebus "alveola/internal/device/identity/adapter/bus"
	runtimemqtt "alveola/internal/device/runtime/adapter/mqtt"
	"alveola/internal/device/runtime/app/liveness"
	gatewaybus "alveola/internal/gateway/adapter/bus"
	"alveola/internal/gateway/app/session"
	identitybus "alveola/internal/identity/adapter/bus"
	"alveola/internal/identity/app/recovery"
	monitoringbus "alveola/internal/monitoring/adapter/bus"
	notificationbus "alveola/internal/notification/adapter/bus"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/pg"
	schedulerbus "alveola/internal/scheduler/adapter/bus"
	ingestionbus "alveola/internal/telemetry/ingestion/adapter/bus"
)

// PublicServer — слушатель клиентского API и BFF (http.addr).
type PublicServer struct{ *httpx.Server }

// SupportServer — слушатель консоли поддержки (http.support_addr).
type SupportServer struct{ *httpx.Server }

// ConsoleSessions — сессии входа в консоль поддержки через BFF (R1.4.1):
// менеджер области сотрудников, отдельный от сессий веб-клиента. Свой
// тип: Wire различает компоненты по типу. nil в поле — вход в консоль
// через BFF выключен (oidc.platform_redirect_url пуст).
type ConsoleSessions struct{ *session.Manager }

// OpsServer — служебный слушатель: зонды и метрики (http.ops_addr).
type OpsServer struct{ *httpx.Server }

// GRPCServer — слушатель gRPC для выделенных сервисов (grpc.addr, R2.5.1).
type GRPCServer struct{ *grpcx.Server }

// TenantJobs — очередь заданий модуля tenant (схема tenants, R0.4.4).
// Свой тип: очереди модулей — отдельные клиенты river, и Wire различает
// их по типу.
type TenantJobs struct{ *jobs.Client }

// MonitoringJobs — очередь заданий модуля monitoring (схема rules,
// R0.7.4): напоминания по неподтверждённым тревогам.
type MonitoringJobs struct{ *jobs.Client }

// NotificationJobs — notifications.go (R2.4.1: очередь уведомлений в
// RabbitMQ).

// DeviceRuntime — фоновые циклы модуля device/runtime (R0.5.5):
// подписчик признаков живости и обход индекса присутствия с засевом.
// Подписка на device.binding.changed — у шины.
type DeviceRuntime struct {
	// Heartbeats — подписчик признаков живости: MQTT в процессе либо топик
	// device.heartbeat.v1 моста при bus.driver=kafka (R2.2.5).
	Heartbeats interface{ Run(context.Context) error }
	// Acks — подписчик подтверждений команд (R1.2.3).
	Acks    *runtimemqtt.AckSubscriber
	Sweeper *liveness.Sweeper
	// Tracker — сигналы состояния связи: вебхук присутствия брокера на
	// служебном слушателе (R1.2.5).
	Tracker *liveness.Tracker
}

// Run выполняет циклы до отмены ctx.
func (r *DeviceRuntime) Run(ctx context.Context) error {
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return r.Heartbeats.Run(gctx) })
	g.Go(func() error { return r.Acks.Run(gctx) })
	g.Go(func() error { return r.Sweeper.Run(gctx) })
	return g.Wait()
}

// App — собранное приложение. Поля заполняет Wire (wire.Struct): у
// каждого слушателя свой тип, потому что Wire различает зависимости по
// типу, а три *httpx.Server для него неразличимы.
type App struct {
	Logger *slog.Logger
	Health *httpx.Health
	DB     *pg.Pool
	Bus    EventBus
	// Ingestion — подписчик MQTT конвейера приёма (R0.3.4).
	Ingestion *ingestionbus.RawConsumer
	// Monitoring — подписки модуля Monitoring & Rules (R0.3.5). Своего
	// цикла у них нет: события доставляет шина; поле нужно, чтобы граф
	// Wire собрал модуль и зарегистрировал подписки до запуска шины.
	Monitoring *monitoringbus.Consumers
	// Notifications — подписка модуля Notifications на alerts.events
	// (R0.3.6); как и у Monitoring, цикл — у шины.
	Notifications *notificationbus.Consumer
	// NotificationSystem — подписка модуля Notifications на
	// notifications.requested: письма-приглашения (R0.4.7); цикл — у шины.
	NotificationSystem *notificationbus.System
	// NotificationMembers — подписка модуля Notifications на
	// tenant.member.changed: каналы участников (R0.8.1); цикл — у шины.
	NotificationMembers *notificationbus.Members
	// IdentityMembers — подписка модуля identity на tenant.member.changed
	// (R0.4.3); цикл — у шины.
	IdentityMembers *identitybus.Members
	// GatewayMembers — подписка Gateway на tenant.member.changed:
	// завершение сессий при смене роли и исключении (R0.4.8); цикл — у
	// шины.
	GatewayMembers *gatewaybus.Members
	// GatewayBindings — подписка Gateway на device.binding.changed: сброс
	// решений о доступе по устройству (R1.3.3); цикл — у шины.
	GatewayBindings *gatewaybus.Bindings
	// GatewayTenantStatus — широковещательная подписка Gateway на
	// tenant.status.changed: сброс кэша состояния организации на каждой
	// реплике (EN-R2.2b, R2.2.2); цикл — у шины.
	GatewayTenantStatus *gatewaybus.TenantStatus
	// DeviceTenantStatus — подписка модуля device/identity на
	// tenant.status.changed (R0.4.4); цикл — у шины.
	DeviceTenantStatus *devicebus.TenantStatus
	// DeviceCommands — подписка модуля device/identity на
	// device.command.changed: интервал в карточке (R1.2.3); цикл — у шины.
	DeviceCommands *devicebus.Commands
	// SchedulerRetention — подписка планировщика на tenant.status.changed:
	// срок хранения показаний по тарифу (R0.6.5); цикл — у шины.
	SchedulerRetention *schedulerbus.TenantStatus
	// AdminActivity — подписки модуля admin на activity.recorded и
	// tenant.status.changed: журнал действий организации (R2.7.1); цикл —
	// у шины.
	AdminActivity *adminbus.Activity
	// TenantJobs — задания модуля tenant: окончание пробного периода
	// (R0.4.4).
	TenantJobs *TenantJobs
	// MonitoringJobs — задания модуля monitoring: напоминания (R0.7.4).
	MonitoringJobs *MonitoringJobs
	// NotificationJobs — задания доставки оповещений (R0.8.2).
	NotificationJobs *NotificationJobs
	// SchedulerJobs — задания модуля Scheduler (R1.5.1): периодические
	// задания лидера river и задания заявок на выгрузку и удаление данных.
	SchedulerJobs *SchedulerJobs
	// Recovery — очередь восстановления доступа модуля identity (R0.4.5).
	Recovery *recovery.Service
	// Runtime — состояние связи устройств (R0.5.5).
	Runtime *DeviceRuntime
	Public  PublicServer
	Support SupportServer
	// Device — точка входа устройств (R1.1.2); выключена без
	// provisioning.addr.
	Device DeviceServer
	// Provisioning — выпуск и отзыв сертификатов устройств (R1.1.3,
	// R1.1.5): цикл обновления списка отзыва; выключен без
	// provisioning.addr.
	Provisioning Provisioning
	// GRPC — контракты модулей монолита для выделенных сервисов (R2.5.1);
	// выключен без grpc.addr.
	GRPC GRPCServer
	Ops  OpsServer
}

// Run выполняет компоненты приложения до отмены ctx или до отказа
// любого из них (тогда останавливаются и остальные — errgroup).
//
// Порядок остановки:
//  1. снимается готовность (/readyz → 503), чтобы балансировщик
//     перестал направлять новые запросы;
//  2. клиентский слушатель, слушатель поддержки, точка входа устройств и
//     слушатель gRPC перестают принимать соединения и дожидаются запросов
//     в полёте;
//  3. служебный слушатель останавливается последним: пока идут запросы,
//     метрики и зонды должны оставаться доступными.
func (a *App) Run(ctx context.Context) error {
	g, gctx := errgroup.WithContext(ctx)

	// Служебный слушатель живёт дольше gctx: его останавливает stopOps
	// после остановки остальных слушателей. Если откажет он сам, gctx
	// отменится, и остальные слушатели остановятся тоже.
	opsCtx, stopOps := context.WithCancel(context.WithoutCancel(ctx))
	defer stopOps()
	g.Go(func() error { return a.Ops.Serve(opsCtx) })

	g.Go(func() error {
		<-gctx.Done()
		a.Health.SetShuttingDown()
		return nil
	})

	// Шина событий: публикаторы outbox и обработчики подписчиков. При
	// остановке дожидается выполняемых обработчиков (не дольше 10 с).
	g.Go(func() error { return a.Bus.Run(gctx) })

	// Задания модуля tenant (окончание пробного периода). При остановке
	// дожидаются выполняемых заданий (не дольше 10 с).
	g.Go(func() error { return a.TenantJobs.Run(gctx) })

	// Напоминания по неподтверждённым тревогам (R0.7.4). Выполняемое
	// напоминание при остановке завершается (не дольше 10 с): его эффект и
	// отметка о завершении — одна транзакция.
	g.Go(func() error { return a.MonitoringJobs.Run(gctx) })

	// Доставка оповещений (R0.8.2): очереди critical и default со своими
	// пулами. Выполняемая доставка при остановке завершается (не дольше
	// 10 с); прерванная повторится — с тем же Message-ID.
	g.Go(func() error { return a.NotificationJobs.Run(gctx) })

	// Задания планировщика (R1.5.1). Прерванный при остановке прогон
	// возобновляется повтором river: эффекты заданий идемпотентны.
	g.Go(func() error { return a.SchedulerJobs.Run(gctx) })

	// Восстановление доступа: письма Keycloak по запросам из очереди.
	g.Go(func() error { return a.Recovery.Run(gctx) })

	// Конвейер приёма телеметрии: подписка MQTT. При остановке
	// отключается от брокера; неподтверждённое сообщение брокер
	// переотправит другой реплике.
	g.Go(func() error { return a.Ingestion.Run(gctx) })

	// Device Runtime: признаки живости и обход индекса присутствия.
	g.Go(func() error { return a.Runtime.Run(gctx) })

	// Список отзыва сертификатов устройств (R1.1.5): получение у центра раз
	// в 10 с; брокер забирает его со служебного слушателя.
	g.Go(func() error { return a.Provisioning.Run(gctx) })

	business, bctx := errgroup.WithContext(gctx)
	business.Go(func() error { return a.Public.Serve(bctx) })
	business.Go(func() error { return a.Support.Serve(bctx) })
	business.Go(func() error { return a.Device.Serve(bctx) })
	business.Go(func() error { return a.GRPC.Serve(bctx) })
	g.Go(func() error {
		err := business.Wait()
		stopOps()
		return err
	})

	err := g.Wait()
	if err == nil {
		a.Logger.InfoContext(ctx, "приложение остановлено")
	}
	return err
}
