package pg

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// NotificationsGroup — группа прав на схему notifications: в неё входят
// пользователь сервиса и, пока модуль работает в процессе, alveola.
const NotificationsGroup = "alveola_svc_notifications"

// IngestionGroup — группа прав на схему ingestion (R2.5.3): исходящая
// таблица конвейера приёма.
const IngestionGroup = "alveola_svc_ingestion"

// RulesGroup — группа прав на схему rules (R2.5.4): правила, тревоги,
// очередь напоминаний, исходящая таблица.
const RulesGroup = "alveola_svc_rules"

// RuntimeGroup — группа прав на схему runtime (R2.5.4): команды
// устройствам и исходящая таблица.
const RuntimeGroup = "alveola_svc_runtime"

// DevicesGroup — группа прав на схему devices (R2.5.5): реестр устройств,
// коды привязки, сертификаты, прошивки, очередь заданий схемы, исходящая
// таблица.
const DevicesGroup = "alveola_svc_devices"

// Группы прав на схемы сервисов R2.5.6: tenants (организации, участники,
// площадки, заявки, очередь заданий, исходящая таблица), profiles
// (профили и корпоративный вход), audit (журналы операторов и действий,
// сводка состояния), scheduler (очередь river и журнал запусков).
const (
	TenantsGroup   = "alveola_svc_tenants"
	ProfilesGroup  = "alveola_svc_profiles"
	AuditGroup     = "alveola_svc_audit"
	SchedulerGroup = "alveola_svc_scheduler"
)

// ServiceAccess — членства пользователя alveola, переходящие к выделенному
// сервису: Inherit — группы прав на схему (наследуются), Set — служебные
// роли схемы (только SET ROLE).
type ServiceAccess struct {
	Schema  string
	Inherit []string
	Set     []string
}

// ServiceAccesses — схемы выделенных сервисов в порядке выделения.
var ServiceAccesses = []ServiceAccess{
	{Schema: "notifications", Inherit: []string{NotificationsGroup}, Set: []string{RoleNotificationsEraser.String()}},
	{Schema: "ingestion", Inherit: []string{IngestionGroup}},
	{Schema: "rules", Inherit: []string{RulesGroup}, Set: []string{RoleRulesEraser.String()}},
	{Schema: "runtime", Inherit: []string{RuntimeGroup}, Set: []string{RoleRuntimeEraser.String(), RoleRuntimeSeeder.String()}},
	// Роли привязки, отвязки, разрешения устройства и выпуска сертификатов
	// нужны только модулям устройств. И-8 (alveola_liveness_seeder) здесь
	// нет: её берёт публикатор отношений устройств (alveola
	// outbox-publisher device), а он остаётся в образе монолита.
	{Schema: "devices", Inherit: []string{DevicesGroup}, Set: []string{RoleBinder.String(), RolePlatformAdmin.String(),
		RoleValidator.String(), RoleProvisioner.String()}},
	// И-24 (публикатор tenants.outbox) здесь нет, как И-23 у устройств: её
	// берёт публикатор отношений организаций в образе монолита.
	{Schema: "tenants", Inherit: []string{TenantsGroup}, Set: []string{RoleTenantsEraser.String()}},
	{Schema: "profiles", Inherit: []string{ProfilesGroup}, Set: []string{RoleProfilesEraser.String()}},
	{Schema: "audit", Inherit: []string{AuditGroup}},
	{Schema: "scheduler", Inherit: []string{SchedulerGroup}},
}

// ServiceAccessRoles — роли alveola, членством в которых управляет не
// миграция и не манифест кластера, а ApplyServiceAccess: их нет в inRoles,
// иначе оператор CloudNativePG вернул бы отозванное.
var ServiceAccessRoles = func() []string {
	var out []string
	for _, a := range ServiceAccesses {
		out = append(out, a.Inherit...)
		out = append(out, a.Set...)
	}
	return out
}()

// ServiceGroups — группы прав на схемы сервисов: alveola наследует их,
// пока модуль работает в процессе.
var ServiceGroups = func() []string {
	var out []string
	for _, a := range ServiceAccesses {
		out = append(out, a.Inherit...)
	}
	return out
}()

// ApplyServiceAccess приводит права пользователя alveola на схемы
// выделенных сервисов к месту работы модулей (R2.5.2–R2.5.4): схема в
// detached — модуль выделен в сервис, членство отзывается; иначе —
// выдаётся, так откат к модулю в процессе возвращает права тем же шагом.
// Выполняет владелец схем: роли созданы им, и членство выдано от его
// имени. Повтор безопасен.
func ApplyServiceAccess(ctx context.Context, conn *pgx.Conn, detached map[string]bool) error {
	for _, a := range ServiceAccesses {
		var stmts []string
		for _, r := range a.Inherit {
			stmts = append(stmts, grantOrRevoke(r, "WITH INHERIT TRUE, SET FALSE", detached[a.Schema]))
		}
		for _, r := range a.Set {
			stmts = append(stmts, grantOrRevoke(r, "WITH INHERIT FALSE, SET TRUE", detached[a.Schema]))
		}
		for _, stmt := range stmts {
			if _, err := conn.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("pg: права на схему %s: %w", a.Schema, err)
			}
		}
	}
	return nil
}

func grantOrRevoke(role, with string, revoke bool) string {
	if revoke {
		return "REVOKE " + role + " FROM alveola"
	}
	return "GRANT " + role + " TO alveola " + with
}
