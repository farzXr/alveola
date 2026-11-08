package testkit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	bobpgx "github.com/stephenafamo/bob/drivers/pgx"

	"alveola/internal/platform/crypto"
	"alveola/internal/platform/testkit/models"
)

// probesPerTenant — строк таблицы-образца у каждой организации фикстуры.
const probesPerTenant = 3

// Tenant — организация фикстуры двух организаций.
type Tenant struct {
	// ID — tenant_id организации.
	ID uuid.UUID
	// Name — «tenant-A» или «tenant-B» (10-test-strategy.md, раздел 5, шаг 1).
	Name string
	// Probes — идентификаторы строк testkit.tenant_probe организации.
	Probes []uuid.UUID
	// AuditIDs — записи audit.audit_log о действиях над организацией (R0.2.7).
	AuditIDs []uuid.UUID
	// OutboxIDs — неопубликованные записи исходящей таблицы-образца
	// testkit.outbox (R0.2.8): на них проверяется строка И-3 реестра.
	OutboxIDs []uuid.UUID
	// DeviceIDs — привязанные устройства организации в devices.devices
	// (R0.3.2): на них проверяется строка И-4 реестра.
	DeviceIDs []uuid.UUID
	// RuleIDs, AlertIDs — правило устройства и открытая тревога по нему в
	// схеме rules (R0.3.5); у тревоги есть и состояние оценки
	// rules.rule_eval_state.
	RuleIDs  []uuid.UUID
	AlertIDs []uuid.UUID
	// DeliveryIDs — запись журнала доставки оповещения о тревоге в
	// notifications.notification_deliveries (R0.3.6); у тревоги есть и
	// строка notifications.alert_progress (R0.8.4).
	DeliveryIDs []uuid.UUID
	// UserIDs — участники организации в tenants.users (владелец, R0.4.3);
	// у каждого — профиль profiles.profiles с тем же идентификатором.
	UserIDs []uuid.UUID
	// InvitationIDs — действующее приглашение владельца в
	// tenants.invitations (R0.4.7) и InvitationTokens — его токен: в
	// таблице хранится только хеш, а строка И-5 реестра проверяется
	// поиском по нему.
	InvitationIDs    []uuid.UUID
	InvitationTokens []string
	// ChannelIDs — контактный канал владельца в
	// notifications.contact_channels (R0.8.1): адрес учётной записи,
	// подтверждённый, шифротекст — ключом организации (KeyVersions) под
	// TestMasterKey.
	ChannelIDs []uuid.UUID
	// KeyVersions — версии ключа организации в platform.tenant_keys
	// (R0.8.1).
	KeyVersions []int32
	// CommandIDs — принятая команда смены интервала устройства в
	// runtime.device_commands (R1.2.3).
	CommandIDs []uuid.UUID
	// SiteIDs — площадка организации в tenants.sites (R1.3.5): без
	// закреплённых устройств — устройство фикстуры нераспределено.
	SiteIDs []uuid.UUID
	// DataRequestIDs — исполненная заявка владельца на выгрузку данных в
	// tenants.data_requests (R1.5.2).
	DataRequestIDs []uuid.UUID
	// ActivityIDs — действующая запись журнала действий организации
	// audit.activity_log о заявке на выгрузку (R2.7.1).
	ActivityIDs []uuid.UUID
}

// Tenants — фикстура двух организаций.
type Tenants struct {
	A, B Tenant
}

// TwoTenants создаёт в базе db две организации, tenant-A и tenant-B, с
// ресурсами каждая (10-test-strategy.md, раздел 5, шаг 1; 00-conventions.md,
// раздел 12): строка реестра организаций tenants.tenants (R0.3.1),
// привязанное устройство devices.devices (R0.3.2), правило, тревога и
// состояние оценки схемы rules (R0.3.5), запись журнала доставки
// notifications.notification_deliveries (R0.3.6), владелец tenants.users
// с профилем profiles.profiles (R0.4.3), действующее приглашение
// tenants.invitations (R0.4.7), площадка tenants.sites (R1.3.5), заявка на
// выгрузку tenants.data_requests (R1.5.2) и запись о ней в журнале действий
// организации audit.activity_log (R2.7.1), ключ организации platform.tenant_keys и
// контактный канал владельца notifications.contact_channels (R0.8.1) и
// его предпочтения оповещений notifications.notification_preferences
// (R1.6.4), настройка push организации notifications.push_policies
// (R2.7.3), настройки федерации profiles.sso_configs (R1.8.3), номер события тревоги notifications.alert_progress (R0.8.4), строки
// таблицы-образца testkit.tenant_probe, записи исходящей
// таблицы-образца testkit.outbox и записи журнала аудита
// audit.audit_log. Задача, добавляющая таблицу
// организации, дополняет Tenant её идентификаторами и эту функцию — их
// созданием.
//
// Строки вставляются пользователем приложения в транзакции с контекстом
// организации — тем же путём, что InTenantTx, — поэтому фикстура сама
// проходит через политику WITH CHECK. pg не используется: пакет pg в
// своих тестах импортирует testkit.
func TwoTenants(t testing.TB, db PostgresDB) Tenants {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, db.AppDSN)
	if err != nil {
		t.Fatalf("testkit: фикстура двух организаций: %v", err)
	}
	defer func() {
		if err := conn.Close(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("testkit: закрытие соединения фикстуры: %v", err)
		}
	}()

	out := Tenants{
		A: Tenant{ID: uuid.New(), Name: "tenant-A"},
		B: Tenant{ID: uuid.New(), Name: "tenant-B"},
	}
	for _, tenant := range []*Tenant{&out.A, &out.B} {
		if err := seedTenant(ctx, conn, tenant); err != nil {
			t.Fatalf("testkit: фикстура %s: %v", tenant.Name, err)
		}
	}
	return out
}

func seedTenant(ctx context.Context, conn *pgx.Conn, tenant *Tenant) (err error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback(context.WithoutCancel(ctx)))
		}
	}()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant.ID.String()); err != nil {
		return err
	}
	// Строка реестра организаций (R0.3.1). Модели модуля tenant фикстуре
	// недоступны по правилам depguard (platform не импортирует модули),
	// поэтому — SQL-строкой с теми же значениями, что даёт служебное
	// создание организации на пробном тарифе.
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenants.tenants (tenant_id, name, plan, status, trial_ends_at)
		VALUES ($1, $2, 'TRIAL', 'TRIAL', now() + interval '14 days')`,
		tenant.ID, tenant.Name); err != nil {
		return err
	}
	// Привязанное устройство (R0.3.2) — с теми же значениями, что даёт
	// служебная регистрация alveola device register.
	deviceID := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO devices.devices (device_id, tenant_id, serial_number, status, tenant_status,
		                             retention_days, binding_generation, bound_at)
		VALUES ($1, $2, $3, 'BOUND', 'TRIAL', 14, 1, now())`,
		deviceID, tenant.ID, tenant.Name+"-device-1"); err != nil {
		return err
	}
	tenant.DeviceIDs = append(tenant.DeviceIDs, deviceID)
	// Проекция закреплённых устройств (R2.5.5) — как после засева
	// миграцией 2079907: отчёт об использовании считает по ней.
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenants.device_usage (tenant_id, device_id, bound, generation, changed_at)
		VALUES ($1, $2, true, 1, now())`, tenant.ID, deviceID); err != nil {
		return err
	}

	// Площадка (R1.3.5) — пустая: устройство фикстуры остаётся
	// нераспределённым, как после служебной регистрации.
	siteID := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenants.sites (site_id, tenant_id, name, created_at) VALUES ($1, $2, $3, now())`,
		siteID, tenant.ID, tenant.Name+"-site-1"); err != nil {
		return err
	}
	tenant.SiteIDs = append(tenant.SiteIDs, siteID)

	// Правило устройства, сработавшая по нему тревога и состояние оценки
	// (R0.3.5): правило «CO₂ > 1000 ppm» со срабатыванием на первом
	// показании.
	ruleID, alertID := uuid.New(), uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO rules.rules (rule_id, tenant_id, device_id, scope, metric, operator, value,
		                         for_duration_sec, severity)
		VALUES ($1, $2, $3, 'DEVICE', 'CO2_PPM', 'GT', 1000, 0, 'WARNING')`,
		ruleID, tenant.ID, deviceID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO rules.alerts (alert_id, tenant_id, device_id, rule_id, kind, state, dedup_key, severity,
		                          metric, value, threshold, seq, triggered_at)
		VALUES ($1, $2, $3, $4, 'THRESHOLD_BREACH', 'FIRING', $5, 'WARNING', 'CO2_PPM', 1200, 1000,
		        nextval('rules.alert_event_seq'), now())`,
		alertID, tenant.ID, deviceID, ruleID,
		tenant.ID.String()+":"+deviceID.String()+":"+ruleID.String()+":THRESHOLD_BREACH"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO rules.rule_eval_state (tenant_id, rule_id, device_id, phase, since_at, updated_at)
		VALUES ($1, $2, $3, 'FIRING', now(), now())`, tenant.ID, ruleID, deviceID); err != nil {
		return err
	}
	tenant.RuleIDs = append(tenant.RuleIDs, ruleID)
	tenant.AlertIDs = append(tenant.AlertIDs, alertID)

	// Команда смены интервала устройства, ещё не доставленная (R1.2.3).
	commandID := uuid.Must(uuid.NewV7())
	if _, err := tx.Exec(ctx, `
		INSERT INTO runtime.device_commands (command_id, tenant_id, device_id, kind, state, telemetry_interval_sec,
		                                     requested_by_type, requested_by_id, created_at, expires_at, updated_at)
		VALUES ($1, $2, $3, 'SET_TELEMETRY_INTERVAL', 'ACCEPTED', 60, 'USER', $4, now(), now() + interval '1 day', now())`,
		commandID, tenant.ID, deviceID, tenant.Name+"-owner"); err != nil {
		return err
	}
	tenant.CommandIDs = append(tenant.CommandIDs, commandID)

	// Отправленное оповещение о тревоге (R0.3.6) — те же значения, что
	// пишет доставка скелета на адрес из конфигурации.
	deliveryID := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO notifications.notification_deliveries (delivery_id, tenant_id, alert_id, channel, status,
		                                                   address_masked, provider_message_id, attempt, sent_at)
		VALUES ($1, $2, $3, 'EMAIL', 'SENT', 'a***@alveola.local', $4, 1, now())`,
		deliveryID, tenant.ID, alertID, "<"+deliveryID.String()+"@alveola.local>"); err != nil {
		return err
	}
	tenant.DeliveryIDs = append(tenant.DeliveryIDs, deliveryID)
	// Номер последнего обработанного события тревоги у Notifications
	// (SeqGuard, R0.8.4).
	if _, err := tx.Exec(ctx, `
		INSERT INTO notifications.alert_progress (alert_id, tenant_id, last_seq, state)
		VALUES ($1, $2, 1, 'FIRING')`, alertID, tenant.ID); err != nil {
		return err
	}

	// Ключ организации (R0.8.1) — тем же путём, что crypto.TenantKeys
	// модулей: версия 1 создаётся при первом шифровании в этой же
	// транзакции. Адреса учётных записей — шифротекстом и имитовставкой
	// (FR-28c, R0.10.8): поля с метками модулей tenant
	// (domain.AccountEmailField) и identity (domain.EmailField) —
	// повторены строками, модели модулей фикстуре недоступны; совпадение
	// меток проверяют модули, читающие фикстуру (набор изоляции).
	keys, err := crypto.NewTenantKeys(TestMasterKey, txKeyStore{tx: tx})
	if err != nil {
		return err
	}
	mac, err := crypto.NewMAC(TestHMACKey)
	if err != nil {
		return err
	}
	accountEmails := crypto.NewField(keys, mac, "alveola.account-email.v1")
	profileEmails := crypto.NewField(keys, nil, "alveola.profile-email.v1")

	// Владелец организации и его профиль (R0.4.3) — те же значения, что
	// дают регистрация организации и первый вход владельца.
	ownerID, ownerEmail := uuid.New(), strings.ToLower(tenant.Name)+"-owner@example.test"
	ownerSealed, err := accountEmails.Seal(ctx, tenant.ID, ownerID, ownerEmail)
	if err != nil {
		return err
	}
	ownerMAC, err := accountEmails.Lookup(tenant.ID, ownerEmail)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenants.users (user_id, tenant_id, idp_subject_id, email_ciphertext, email_hmac, display_name,
		                           org_role, status)
		VALUES ($1, $2, $3, $4, $5, 'Владелец', 'OWNER', 'ACTIVE')`,
		ownerID, tenant.ID, ownerID.String(), ownerSealed, ownerMAC); err != nil {
		return err
	}
	profileSealed, err := profileEmails.Seal(ctx, tenant.ID, ownerID, ownerEmail)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO profiles.profiles (user_id, tenant_id, idp_subject_id, email_ciphertext, email_verified,
		                               display_name, status)
		VALUES ($1, $2, $3, $4, true, 'Владелец', 'ACTIVE')`,
		ownerID, tenant.ID, ownerID.String(), profileSealed); err != nil {
		return err
	}
	tenant.UserIDs = append(tenant.UserIDs, ownerID)

	// Настройки федерации корпоративного провайдера (R1.8.3): OIDC,
	// подтверждена, домен example.test.
	if _, err := tx.Exec(ctx, `
		INSERT INTO profiles.sso_configs (tenant_id, idp_alias, protocol, metadata_url, client_id, allowed_email_domains,
		                                  enabled, status, verified_at, created_at, updated_at)
		VALUES ($1, $2, 'OIDC', 'https://idp.example.test/.well-known/openid-configuration',
		        'alveola', ARRAY['example.test'], true, 'ACTIVE', now(), now(), now())`, tenant.ID, "sso-"+tenant.ID.String()); err != nil {
		return err
	}

	// Исполненная заявка владельца на выгрузку данных (R1.5.2): срок —
	// 30 дней, архив истёк и удалён.
	requestID := uuid.Must(uuid.NewV7())
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenants.data_requests (request_id, tenant_id, kind, status, requested_by_user_id, export_uri,
		                                   export_expires_at, requested_at, due_at, completed_at, updated_at)
		VALUES ($1, $2, 'EXPORT', 'COMPLETED', $3, $4, now() - interval '1 day', now() - interval '8 days',
		        now() + interval '22 days', now() - interval '8 days', now())`,
		requestID, tenant.ID, ownerID, "s3://exports/exports/"+tenant.ID.String()+"/"+requestID.String()+".zip"); err != nil {
		return err
	}
	tenant.DataRequestIDs = append(tenant.DataRequestIDs, requestID)

	// Запись журнала действий организации о той же заявке (R2.7.1):
	// действующая — срок хранения не истёк. Пишет её потребитель модуля
	// admin рабочей ролью в контексте организации, как здесь.
	activityID := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO audit.activity_log (activity_id, tenant_id, actor_type, actor_id, action, target_type, target_id,
		                                occurred_at, expires_at, recorded_at)
		VALUES ($1, $2, 'USER', $3, 'DATA_EXPORT_REQUESTED', 'data_request', $4, now() - interval '8 days',
		        now() + interval '22 days', now() - interval '8 days')`,
		activityID, tenant.ID, ownerID.String(), requestID.String()); err != nil {
		return err
	}
	tenant.ActivityIDs = append(tenant.ActivityIDs, activityID)

	// Действующее приглашение от владельца (R0.4.7) — те же значения, что
	// даёт InviteUser: хеш токена SHA-256 в шестнадцатеричной записи, срок
	// — неделя.
	invitationID, token := uuid.New(), tenant.Name+"-invitation-token-0123456789abcdef"
	sum := sha256.Sum256([]byte(token))
	guestEmail := strings.ToLower(tenant.Name) + "-guest@example.test"
	guestSealed, err := accountEmails.Seal(ctx, tenant.ID, invitationID, guestEmail)
	if err != nil {
		return err
	}
	guestMAC, err := accountEmails.Lookup(tenant.ID, guestEmail)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenants.invitations (invitation_id, tenant_id, email_ciphertext, email_hmac, role, token_hash,
		                                 invited_by_user_id, status, expires_at)
		VALUES ($1, $2, $3, $4, 'VIEWER', $5, $6, 'PENDING', now() + interval '7 days')`,
		invitationID, tenant.ID, guestSealed, guestMAC, hex.EncodeToString(sum[:]), ownerID); err != nil {
		return err
	}
	tenant.InvitationIDs = append(tenant.InvitationIDs, invitationID)
	tenant.InvitationTokens = append(tenant.InvitationTokens, token)

	// Ключ организации и контактный канал владельца (R0.8.1) — тем же
	// путём, что channels.Manager.SyncAccountEmail: адрес учётной записи
	// шифруется ключом организации (версия 1 создаётся при первом
	// шифровании), связанные данные — метка и идентификатор канала
	// (channels.addressAAD); имитовставка — ключом TestHMACKey по тому же
	// сообщению, что channels.Manager.mac: менеджер каналов над фикстурой
	// (набор изоляции) находит этот канал, а не заводит второй.
	channelID := uuid.New()
	sealed, err := keys.Seal(ctx, tenant.ID, []byte(ownerEmail), []byte("alveola.contact.v1|"+channelID.String()))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO notifications.contact_channels (channel_id, user_id, tenant_id, channel, address_ciphertext,
		                                            address_hmac, address_masked, verification_status, verified_at)
		VALUES ($1, $2, $3, 'EMAIL', $4, $5, $6, 'VERIFIED', now())`,
		channelID, ownerID, tenant.ID, sealed, mac.Sum([]byte("alveola.contact.v1|"+tenant.ID.String()+"|EMAIL|"+ownerEmail)),
		string(ownerEmail[0])+"***@example.test"); err != nil {
		return err
	}
	tenant.ChannelIDs = append(tenant.ChannelIDs, channelID)
	tenant.KeyVersions = append(tenant.KeyVersions, 1)

	// Предпочтения оповещений владельца (R1.6.4): только почта, окно «Не
	// беспокоить» по Москве, критические в окне — почтой.
	if _, err := tx.Exec(ctx, `
		INSERT INTO notifications.notification_preferences (tenant_id, user_id, enabled_channels, dnd_from, dnd_to,
		                                                    dnd_timezone, critical_channel_during_dnd, updated_at)
		VALUES ($1, $2, '["EMAIL"]', '22:00', '07:00', 'Europe/Moscow', 'EMAIL', now())`, tenant.ID, ownerID); err != nil {
		return err
	}

	// Настройка push организации (R2.7.3, EN-R2.7c): владелец включил
	// push, приняв предупреждение версии notification/port.OwnerPushNoticeVersion.
	if _, err := tx.Exec(ctx, `
		INSERT INTO notifications.push_policies (tenant_id, enabled, owner_notice_version, changed_by_user_id, changed_at)
		VALUES ($1, true, '2026-10-owner-push-1', $2, now())`, tenant.ID, ownerID); err != nil {
		return err
	}

	exec := bobpgx.NewTx(tx, nil)
	tid := sql.Null[uuid.UUID]{V: tenant.ID, Valid: true}
	for i := range probesPerTenant {
		id := uuid.New()
		payload := fmt.Sprintf("%s-%d", tenant.Name, i+1)
		if _, err := models.TenantProbes.Insert(&models.TenantProbeSetter{
			ProbeID: &id, TenantID: &tid, Payload: &payload,
		}).Exec(ctx, exec); err != nil {
			return err
		}
		tenant.Probes = append(tenant.Probes, id)
	}

	// Запись outbox — тем же путём, что outbox.Writer.Enqueue: рабочая
	// роль в транзакции с контекстом организации. Пакет outbox фикстуре
	// недоступен: он импортирует pg, а тесты pg импортируют testkit.
	outboxID := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO testkit.outbox (id, tenant_id, relation_key, kind, topic, event_type,
		                            payload, created_at)
		VALUES ($1, $2, $3, 'DOMAIN_EVENT', 'testkit.fixture.v1', 'alveola.testkit.v1.Fixture',
		        '{}', now())`,
		outboxID, tenant.ID, tenant.ID.String()); err != nil {
		return err
	}
	tenant.OutboxIDs = append(tenant.OutboxIDs, outboxID)

	// Журнал аудита пишет только роль alveola_audit_writer (pg.AuditPool);
	// модели Bob модуля admin фикстуре недоступны по правилам depguard,
	// поэтому — SQL-строкой.
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE alveola_audit_writer`); err != nil {
		return err
	}
	auditID := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO audit.audit_log (audit_id, tenant_id, actor_type, actor_id, action,
		                             target_type, target_id, reason_code, phase, outcome)
		VALUES ($1, $2, 'PLATFORM_OPERATOR', 'op-fixture', 'CLIENT_DATA_VIEWED',
		        'tenant', $3, 'SUPPORT_REQUEST', 'SINGLE', 'SUCCEEDED')`,
		auditID, tenant.ID, tenant.ID.String()); err != nil {
		return err
	}
	tenant.AuditIDs = append(tenant.AuditIDs, auditID)
	return tx.Commit(ctx)
}
