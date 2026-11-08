package pg

// SystemRole — служебная роль реестра служебных доступов
// (tenant-isolation.md, раздел 5). Роли создаёт миграция
// 0020401_platform_roles.sql (И-10 — 1010301_devices_certificates.sql,
// И-11 — 1040402_platform_dlq_reader.sql, И-12 —
// 1050103_platform_outbox_cleaner.sql, И-13 —
// 1050301_platform_data_eraser.sql, И-15 —
// 2070101_audit_activity_log.sql, И-16 —
// 2079901_notifications_service_user.sql, И-17 —
// 2079903_ingestion_service_user.sql, И-18 и И-19 —
// 2079905_rules_service_user.sql, И-20 и И-21 —
// 2079906_runtime_service_user.sql, И-22 и И-23 —
// 2079908_devices_service_user.sql, И-24 и И-25 —
// 2079909_tenant_service_user.sql, И-26 —
// 2079910_identity_service_user.sql);
// пользователь alveola входит в них без наследования (WITH INHERIT FALSE,
// SET TRUE).
type SystemRole string

// Роли реестра. Номер строки реестра — в комментарии; он же указывается
// в комментарии у каждого вызова InSystemTx.
const (
	// RoleBinder — И-1: привязка устройства к организации (FR-14).
	RoleBinder SystemRole = "alveola_binder"
	// RolePlatformAdmin — И-2: отвязка и перепривязка через функции
	// SECURITY DEFINER (FR-34).
	RolePlatformAdmin SystemRole = "alveola_platform_admin"
	// RoleOutboxPublisher — И-3: публикация записей outbox.
	RoleOutboxPublisher SystemRole = "alveola_outbox_publisher"
	// RoleValidator — И-4: ValidateDevice, разрешение device_id → tenant_id.
	RoleValidator SystemRole = "alveola_validator"
	// RoleInvitationReader — И-5: приём приглашения по токену (FR-7).
	RoleInvitationReader SystemRole = "alveola_invitation_reader"
	// RoleTenantScanner — И-6: фоновые задания по всем организациям.
	RoleTenantScanner SystemRole = "alveola_tenant_scanner"
	// RoleDLQWriter — И-7: запись в platform.failed_messages.
	RoleDLQWriter SystemRole = "alveola_dlq_writer"
	// RoleLivenessSeeder — И-8: привязанные устройства всех организаций —
	// засев индекса обхода живости (FR-23) через порт Device Identity и
	// сверка отношений устройств (R1.3.4). С R2.5.5 — только схема
	// devices: отметки команд засевает И-22.
	RoleLivenessSeeder SystemRole = "alveola_liveness_seeder"
	// RoleAuditReader — И-9: чтение журнала аудита поперёк организаций (FR-35).
	RoleAuditReader SystemRole = "alveola_audit_reader"
	// RoleProvisioner — И-10: выпуск операционного сертификата устройства
	// (FR-13, R1.1.3); роль создаёт 1010301_devices_certificates.sql.
	RoleProvisioner SystemRole = "alveola_provisioner"
	// RoleDLQReader — И-11: чтение классов отказов обработки показаний
	// устройства консолью поддержки (FR-34a, R1.4.4); роль создаёт
	// 1040402_platform_dlq_reader.sql.
	RoleDLQReader SystemRole = "alveola_dlq_reader"
	// RoleOutboxCleaner — И-12: удаление опубликованных записей outbox
	// заданием планировщика (R1.5.1); роль создаёт
	// 1050103_platform_outbox_cleaner.sql.
	RoleOutboxCleaner SystemRole = "alveola_outbox_cleaner"
	// RoleDataEraser — И-13: удаление данных организации по заявке
	// (FR-47, R1.5.3) и данных субъекта (FR-48a, R1.5.5) — только с
	// контекстом организации; роль создаёт 1050301_platform_data_eraser.sql.
	RoleDataEraser SystemRole = "alveola_data_eraser"
	// RoleKeyShredder — И-14: уничтожение ключей организации
	// platform.tenant_keys (FR-47a, R1.5.4) — только с контекстом
	// организации; роль создаёт 1050401_platform_key_shredder.sql.
	RoleKeyShredder SystemRole = "alveola_key_shredder"
	// RoleActivityCleaner — И-15: удаление записей журнала действий
	// организаций audit.activity_log с истёкшим сроком хранения заданием
	// планировщика (FR-35a, R2.7.1); роль создаёт
	// 2070101_audit_activity_log.sql.
	RoleActivityCleaner SystemRole = "alveola_activity_cleaner"
	// RoleNotificationsEraser — И-16: удаление данных организации в схеме
	// notifications (FR-47, R2.5.1) — только с контекстом организации.
	// Отдельна от И-13, потому что ей входит и пользователь сервиса
	// alveola_notifications: общая роль охватывает все схемы.
	RoleNotificationsEraser SystemRole = "alveola_notifications_eraser"
	// RoleIngestionPublisher — И-17: аренда и отметка записей
	// ingestion.outbox публикатором шины выделенного сервиса Telemetry
	// Ingestion (R2.5.3). Отдельна от И-3: та охватывает исходящие таблицы
	// всех модулей.
	RoleIngestionPublisher SystemRole = "alveola_ingestion_publisher"
	// RoleRulesPublisher — И-18: аренда и отметка записей rules.outbox
	// публикатором шины выделенного сервиса Monitoring & Rules (R2.5.4).
	RoleRulesPublisher SystemRole = "alveola_rules_publisher"
	// RoleRulesEraser — И-19: удаление данных организации в схеме rules
	// (FR-47, R2.5.4) — только с контекстом организации. Отдельна от И-13
	// по той же причине, что И-16.
	RoleRulesEraser SystemRole = "alveola_rules_eraser"
	// RoleRuntimePublisher — И-20: аренда и отметка записей runtime.outbox
	// публикатором шины выделенного сервиса Device Runtime (R2.5.4).
	RoleRuntimePublisher SystemRole = "alveola_runtime_publisher"
	// RoleRuntimeEraser — И-21: удаление команд организации в схеме runtime
	// (FR-47, R2.5.4) — только с контекстом организации.
	RoleRuntimeEraser SystemRole = "alveola_runtime_eraser"
	// RoleRuntimeSeeder — И-22: засев отметок недоставленных команд из
	// runtime.device_commands после утраты хранилища живости (FR-19,
	// R2.5.5). До R2.5.5 — часть И-8; отделена, чтобы роль чтения
	// devices.devices не входила в пользователя Device Runtime.
	RoleRuntimeSeeder SystemRole = "alveola_runtime_seeder"
	// RoleDevicesPublisher — И-23: аренда и отметка записей devices.outbox
	// публикатором шины выделенного сервиса devices и публикатором
	// отношений устройств (R2.5.5).
	RoleDevicesPublisher SystemRole = "alveola_devices_publisher"
	// RoleTenantsPublisher — И-24: аренда и отметка записей tenants.outbox
	// публикатором шины выделенного сервиса tenant и публикатором
	// отношений организаций (R2.5.6). Общая И-3 сервису не выдаётся: её
	// политики открывают и чужие исходящие таблицы.
	RoleTenantsPublisher SystemRole = "alveola_tenants_publisher"
	// RoleTenantsEraser — И-25: удаление данных организации в схеме
	// tenants по заявке (R2.5.6); таблицы схемы переходят к ней от И-13.
	RoleTenantsEraser SystemRole = "alveola_tenants_eraser"
	// RoleProfilesEraser — И-26: удаление профилей и настроек входа
	// организации в схеме profiles (R2.5.6); таблицы схемы переходят к ней
	// от И-13.
	RoleProfilesEraser SystemRole = "alveola_profiles_eraser"
)

// SystemRoles — все роли реестра в порядке строк И-1…И-26.
var SystemRoles = []SystemRole{
	RoleBinder,
	RolePlatformAdmin,
	RoleOutboxPublisher,
	RoleValidator,
	RoleInvitationReader,
	RoleTenantScanner,
	RoleDLQWriter,
	RoleLivenessSeeder,
	RoleAuditReader,
	RoleProvisioner,
	RoleDLQReader,
	RoleOutboxCleaner,
	RoleDataEraser,
	RoleKeyShredder,
	RoleActivityCleaner,
	RoleNotificationsEraser,
	RoleIngestionPublisher,
	RoleRulesPublisher,
	RoleRulesEraser,
	RoleRuntimePublisher,
	RoleRuntimeEraser,
	RoleRuntimeSeeder,
	RoleDevicesPublisher,
	RoleTenantsPublisher,
	RoleTenantsEraser,
	RoleProfilesEraser,
}

// AppRole — рабочая роль приложения; ей адресованы политики
// tenant_isolation (FOR ALL TO alveola_app).
const AppRole = "alveola_app"

// NotificationsUser — пользователь входа сервиса Notifications (R2.5.1):
// права только на свою схему (группа alveola_svc_notifications).
const NotificationsUser = "alveola_notifications"

// IngestionUser — пользователь входа сервиса Telemetry Ingestion (R2.5.3):
// права только на исходящую таблицу ingestion.outbox.
const IngestionUser = "alveola_ingestion"

// MonitoringUser — пользователь входа сервиса Monitoring & Rules (R2.5.4):
// права только на схему rules (группа alveola_svc_rules).
const MonitoringUser = "alveola_monitoring"

// RuntimeUser — пользователь входа сервиса Device Runtime (R2.5.4): права
// только на схему runtime (группа alveola_svc_runtime) и засев отметок
// команд (И-22, R2.5.5).
const RuntimeUser = "alveola_runtime"

// DevicesUser — пользователь входа сервиса devices (R2.5.5): Device
// Identity и Device Provisioning, права только на схему devices (группа
// alveola_svc_devices) и роли модулей устройств.
const DevicesUser = "alveola_devices"

// Пользователи входа сервисов R2.5.6: права только на свою схему (группы
// alveola_svc_tenants, alveola_svc_profiles, alveola_svc_audit,
// alveola_svc_scheduler); у Gateway схемы нет — только журнал доставок
// своих подписок (alveola_svc_gateway).
const (
	TenantUser    = "alveola_tenant"
	IdentityUser  = "alveola_identity"
	AdminUser     = "alveola_admin"
	SchedulerUser = "alveola_scheduler"
	GatewayUser   = "alveola_gateway"
	// GatewayGroup — группа прав Gateway: адресат политики журнала доставок.
	GatewayGroup = "alveola_svc_gateway"
)

func (r SystemRole) valid() bool {
	for _, known := range SystemRoles {
		if r == known {
			return true
		}
	}
	return false
}

// String — имя роли в базе.
func (r SystemRole) String() string { return string(r) }
