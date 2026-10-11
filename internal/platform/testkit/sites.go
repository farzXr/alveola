package testkit

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/crypto"
)

// Sites — площадки внутри одной организации для шагов 10–11 набора
// изоляции (10-test-strategy.md, раздел 5; R1.3.10): площадки site-A1 и
// site-A2, по устройству с правилом и открытой тревогой на каждой,
// нераспределённое устройство организации и пользователь с ролью только
// на site-A1.
type Sites struct {
	// SiteA1 — площадка фикстуры двух организаций (Tenant.SiteIDs[0]),
	// SiteA2 — вторая площадка той же организации.
	SiteA1, SiteA2 uuid.UUID
	// DeviceA1, DeviceA2 — привязанные устройства, закреплённые за SiteA1
	// и SiteA2.
	DeviceA1, DeviceA2 uuid.UUID
	// Unassigned — нераспределённое устройство (Tenant.DeviceIDs[0]).
	Unassigned uuid.UUID
	// RuleA1, AlertA1, RuleA2, AlertA2 — правило устройства и открытая
	// тревога по нему на каждой площадке (площадка тревоги — снимок).
	RuleA1, AlertA1 uuid.UUID
	RuleA2, AlertA2 uuid.UUID
	// SiteUser — участник без роли уровня организации с ролью OPERATOR
	// только на SiteA1 (R1.3.6); SiteUserEmail — адрес его учётной записи.
	SiteUser      uuid.UUID
	SiteUserEmail string
}

// SiteLayer добавляет организации tenant (фикстура TwoTenants) слой
// площадок Sites. Строки вставляются пользователем приложения в
// транзакции с контекстом организации, как в TwoTenants: фикстура сама
// проходит через политики WITH CHECK. Проекция площадок устройств
// rules.device_sites (R1.3.7) заполняется так, как её заполнило бы
// событие закрепления.
func SiteLayer(t testing.TB, db PostgresDB, tenant Tenant) Sites {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, db.AppDSN)
	if err != nil {
		t.Fatalf("testkit: слой площадок: %v", err)
	}
	defer func() {
		if err := conn.Close(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("testkit: закрытие соединения слоя площадок: %v", err)
		}
	}()
	s := Sites{SiteA1: tenant.SiteIDs[0], SiteA2: uuid.New(), DeviceA1: uuid.New(), DeviceA2: uuid.New(),
		Unassigned: tenant.DeviceIDs[0], RuleA1: uuid.New(), AlertA1: uuid.New(), RuleA2: uuid.New(), AlertA2: uuid.New(),
		SiteUser: uuid.New(), SiteUserEmail: strings.ToLower(tenant.Name) + "-site-user@example.test"}
	if err := seedSites(ctx, conn, tenant, s); err != nil {
		t.Fatalf("testkit: слой площадок %s: %v", tenant.Name, err)
	}
	return s
}

func seedSites(ctx context.Context, conn *pgx.Conn, tenant Tenant, s Sites) (err error) {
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
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenants.sites (site_id, tenant_id, name, created_at) VALUES ($1, $2, $3, now())`,
		s.SiteA2, tenant.ID, tenant.Name+"-site-2"); err != nil {
		return err
	}
	for i, p := range []struct{ device, site, rule, alert uuid.UUID }{
		{s.DeviceA1, s.SiteA1, s.RuleA1, s.AlertA1}, {s.DeviceA2, s.SiteA2, s.RuleA2, s.AlertA2},
	} {
		serial := tenant.Name + "-site-device-" + strconv.Itoa(i+1)
		if _, err := tx.Exec(ctx, `
			INSERT INTO devices.devices (device_id, tenant_id, serial_number, status, tenant_status,
			                             retention_days, binding_generation, bound_at, site_id)
			VALUES ($1, $2, $3, 'BOUND', 'TRIAL', 14, 1, now(), $4)`, p.device, tenant.ID, serial, p.site); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO rules.device_sites (tenant_id, device_id, site_id, changed_at) VALUES ($1, $2, $3, now())`,
			tenant.ID, p.device, p.site); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO rules.rules (rule_id, tenant_id, device_id, scope, metric, operator, value,
			                         for_duration_sec, severity)
			VALUES ($1, $2, $3, 'DEVICE', 'CO2_PPM', 'GT', 1000, 0, 'WARNING')`, p.rule, tenant.ID, p.device); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO rules.alerts (alert_id, tenant_id, device_id, site_id, rule_id, kind, state, dedup_key, severity,
			                          metric, value, threshold, seq, triggered_at)
			VALUES ($1, $2, $3, $4, $5, 'THRESHOLD_BREACH', 'FIRING', $6, 'WARNING', 'CO2_PPM', 1200, 1000,
			        nextval('rules.alert_event_seq'), now())`,
			p.alert, tenant.ID, p.device, p.site, p.rule,
			tenant.ID.String()+":"+p.device.String()+":"+p.rule.String()+":THRESHOLD_BREACH"); err != nil {
			return err
		}
	}

	// Участник только с ролью на площадке: адрес — шифротекстом и
	// имитовставкой, как у владельца фикстуры (FR-28c), роли организации
	// нет (org_role NULL, R1.3.6).
	keys, err := crypto.NewTenantKeys(TestMasterKey, txKeyStore{tx: tx})
	if err != nil {
		return err
	}
	mac, err := crypto.NewMAC(TestHMACKey)
	if err != nil {
		return err
	}
	emails := crypto.NewField(keys, mac, "alveola.account-email.v1")
	sealed, err := emails.Seal(ctx, tenant.ID, s.SiteUser, s.SiteUserEmail)
	if err != nil {
		return err
	}
	lookup, err := emails.Lookup(tenant.ID, s.SiteUserEmail)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenants.users (user_id, tenant_id, idp_subject_id, email_ciphertext, email_hmac, display_name, status)
		VALUES ($1, $2, $3, $4, $5, 'Инженер площадки', 'ACTIVE')`,
		s.SiteUser, tenant.ID, s.SiteUser.String(), sealed, lookup); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenants.user_site_roles (grant_id, tenant_id, user_id, site_id, role, granted_by_user_id, granted_at)
		VALUES ($1, $2, $3, $4, 'OPERATOR', $5, now())`,
		uuid.New(), tenant.ID, s.SiteUser, s.SiteA1, tenant.UserIDs[0]); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
