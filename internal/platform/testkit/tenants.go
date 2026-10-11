package testkit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	bobpgx "github.com/stephenafamo/bob/drivers/pgx"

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
}

// Tenants — фикстура двух организаций.
type Tenants struct {
	A, B Tenant
}

// TwoTenants создаёт в базе db две организации, tenant-A и tenant-B, с
// ресурсами каждая (10-test-strategy.md, раздел 5, шаг 1; 00-conventions.md,
// раздел 12). На R0.2 ресурс один — строки таблицы-образца
// testkit.tenant_probe; задача, добавляющая таблицу организации,
// дополняет Tenant её идентификаторами и эту функцию — их созданием.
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
	return tx.Commit(ctx)
}
