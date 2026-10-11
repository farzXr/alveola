// Package repo — исходящий адаптер модуля tenant к PostgreSQL (схема
// tenants; C4 L4 10e/12-repository.puml). Модели Bob в models/ и
// dberrors/ порождает make gen-db.
package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stephenafamo/bob/types"

	"alveola/internal/platform/pg"
	"alveola/internal/tenant/adapter/repo/models"
	"alveola/internal/tenant/app"
	"alveola/internal/tenant/app/tenants"
	"alveola/internal/tenant/app/trial"
	"alveola/internal/tenant/domain"
)

// TenantRepo — организации в tenants.tenants. Все методы работают в
// транзакции вызывающего (InTenantTx): организация задана её контекстом,
// и аргументом не передаётся (10e/12-repository.puml, noTenantArgRule).
type TenantRepo struct{}

var (
	_ app.Repository = TenantRepo{}
	_ trial.Scanner  = TenantRepo{}
)

// NewTenantRepo возвращает репозиторий.
func NewTenantRepo() TenantRepo { return TenantRepo{} }

// Insert добавляет организацию. Политика WITH CHECK отвергнет строку,
// если tenant_id не совпадает с контекстом транзакции.
func (TenantRepo) Insert(ctx context.Context, tx pgx.Tx, t domain.Tenant) error {
	override, err := encodeOverride(t.Override)
	if err != nil {
		return err
	}
	plan, status := string(t.Plan), string(t.Status)
	created := t.CreatedAt.UTC()
	_, err = models.Tenants.Insert(&models.TenantSetter{
		TenantID:            &t.ID,
		Name:                &t.Name,
		Plan:                &plan,
		Status:              &status,
		CustomLimitOverride: override,
		TrialEndsAt:         nullTime(t.TrialEndsAt),
		CreatedAt:           &created,
		DeletionScheduledAt: nullTime(t.DeletionScheduledAt),
	}).Exec(ctx, pg.Bob(tx))
	if err != nil {
		return fmt.Errorf("tenants.tenants: вставка: %w", err)
	}
	return nil
}

// Current возвращает организацию контекста транзакции. Под политикой RLS
// видна ровно одна строка — своя, — поэтому условия по tenant_id в
// запросе нет: второй источник организации расходился бы с контекстом
// незаметно для политики.
func (TenantRepo) Current(ctx context.Context, tx pgx.Tx) (domain.Tenant, error) {
	row, err := models.Tenants.Query().One(ctx, pg.Bob(tx))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Tenant{}, domain.ErrTenantNotFound
	}
	if err != nil {
		return domain.Tenant{}, fmt.Errorf("tenants.tenants: чтение: %w", err)
	}
	override, err := decodeOverride(row.CustomLimitOverride)
	if err != nil {
		return domain.Tenant{}, err
	}
	return domain.Tenant{
		ID:                  row.TenantID,
		Name:                row.Name,
		Plan:                domain.Plan(row.Plan),
		Status:              domain.Status(row.Status),
		Override:            override,
		TrialEndsAt:         fromNull(row.TrialEndsAt),
		CreatedAt:           row.CreatedAt.UTC(),
		DeletionScheduledAt: fromNull(row.DeletionScheduledAt),
		StatusReason:        row.StatusReason.V,
		BlockedFrom:         domain.Status(row.BlockedFromStatus.V),
	}, nil
}

// UpdateStatus сохраняет статус, окончание пробного периода, основание
// статуса и статус до блокировки организации контекста (переходы статуса:
// подтверждение адреса владельца, R0.4.3; истечение пробного периода,
// R0.4.4; административная блокировка и её снятие, R1.4.3).
func (TenantRepo) UpdateStatus(ctx context.Context, tx pgx.Tx, t domain.Tenant) error {
	tag, err := tx.Exec(ctx, `
		UPDATE tenants.tenants
		SET status = $2, trial_ends_at = $3, status_reason = $4, blocked_from_status = $5
		WHERE tenant_id = $1`, t.ID, string(t.Status), nullTime(t.TrialEndsAt),
		nullString(t.StatusReason), nullString(string(t.BlockedFrom)))
	if err != nil {
		return fmt.Errorf("tenants.tenants: смена статуса: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrTenantNotFound
	}
	return nil
}

// ExpiredTrials — trial.Scanner: выполняется в транзакции под ролью
// alveola_tenant_scanner (И-6), которой выданы четыре колонки реестра —
// поэтому SQL-строкой с явным перечнем (модель Bob читала бы все
// колонки).
func (TenantRepo) ExpiredTrials(ctx context.Context, tx pgx.Tx, now time.Time, limit int) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `
		SELECT tenant_id FROM tenants.tenants
		WHERE status = 'TRIAL' AND trial_ends_at <= $1
		ORDER BY trial_ends_at, tenant_id
		LIMIT $2`, now, limit)
	if err != nil {
		return nil, fmt.Errorf("tenants.tenants: перебор пробных периодов: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("tenants.tenants: перебор пробных периодов: %w", err)
	}
	return ids, nil
}

// Page — tenants.Repository: перечень организаций консоли поддержки
// (R1.4.1) под ролью alveola_tenant_scanner (И-6). SQL-строкой с явным
// перечнем колонок — тех, что выданы роли: модель Bob читала бы все,
// включая индивидуальное расширение пределов. Отбор по названию — ILIKE
// с экранированием % и _ из запроса: подстрока оператора — текст, а не
// шаблон.
func (TenantRepo) Page(ctx context.Context, tx pgx.Tx, f tenants.ListFilter) ([]domain.Tenant, error) {
	statuses := make([]string, 0, len(f.Statuses))
	for _, st := range f.Statuses {
		statuses = append(statuses, string(st))
	}
	var id *uuid.UUID
	if f.ID != uuid.Nil {
		id = &f.ID
	}
	var like *string
	if f.NameLike != "" {
		v := "%" + likeEscaper.Replace(f.NameLike) + "%"
		like = &v
	}
	rows, err := tx.Query(ctx, `
		SELECT tenant_id, name, plan, status, trial_ends_at, created_at
		FROM tenants.tenants
		WHERE tenant_id > $1
		  AND (cardinality($2::text[]) = 0 OR status = ANY ($2))
		  AND ($3::uuid IS NULL OR tenant_id = $3)
		  AND ($4::text IS NULL OR name ILIKE $4)
		ORDER BY tenant_id
		LIMIT $5`, f.After, statuses, id, like, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("tenants.tenants: перечень организаций: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Tenant, error) {
		var (
			t            domain.Tenant
			plan, status string
			trialEnds    *time.Time
		)
		if err := row.Scan(&t.ID, &t.Name, &plan, &status, &trialEnds, &t.CreatedAt); err != nil {
			return domain.Tenant{}, err
		}
		t.Plan, t.Status, t.CreatedAt = domain.Plan(plan), domain.Status(status), t.CreatedAt.UTC()
		if trialEnds != nil {
			t.TrialEndsAt = trialEnds.UTC()
		}
		return t, nil
	})
	if err != nil {
		return nil, fmt.Errorf("tenants.tenants: перечень организаций: %w", err)
	}
	return out, nil
}

// likeEscaper экранирует символы шаблона LIKE (экранирующий символ по
// умолчанию — обратная косая черта).
var likeEscaper = strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)

// TenantIDs — relations.Tenants: все организации, после after по
// возрастанию, не больше limit. Под ролью alveola_tenant_scanner (И-6):
// сверка отношений движка авторизации перебирает организации, а сами
// участники читаются дальше в транзакции каждой организации (R1.3.4).
func (TenantRepo) TenantIDs(ctx context.Context, tx pgx.Tx, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `
		SELECT tenant_id FROM tenants.tenants WHERE tenant_id > $1 ORDER BY tenant_id LIMIT $2`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("tenants.tenants: перебор организаций: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("tenants.tenants: перебор организаций: %w", err)
	}
	return ids, nil
}

// overrideJSON — колонка custom_limit_override: поля сообщения
// alveola.tenant.v1.CustomLimitOverride в snake_case. Отсутствующий
// предел — «не переопределён» (указатель nil), а не ноль.
type overrideJSON struct {
	DeviceLimit          *int32     `json:"device_limit,omitempty"`
	RulesPerDeviceLimit  *int32     `json:"rules_per_device_limit,omitempty"`
	UserLimit            *int32     `json:"user_limit,omitempty"`
	HistoryRetentionDays *int32     `json:"history_retention_days,omitempty"`
	SiteLimit            *int32     `json:"site_limit,omitempty"`
	ReasonCode           string     `json:"reason_code,omitempty"`
	GrantedBy            *actorJSON `json:"granted_by,omitempty"`
	ExpiresAt            time.Time  `json:"expires_at"`
}

type actorJSON struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

func encodeOverride(o *domain.LimitOverride) (*sql.Null[types.JSON[json.RawMessage]], error) {
	if o == nil {
		return &sql.Null[types.JSON[json.RawMessage]]{}, nil
	}
	v := overrideJSON{
		DeviceLimit:          o.DeviceLimit,
		RulesPerDeviceLimit:  o.RulesPerDeviceLimit,
		UserLimit:            o.UserLimit,
		HistoryRetentionDays: o.HistoryRetentionDays,
		SiteLimit:            o.SiteLimit,
		ReasonCode:           o.ReasonCode,
		ExpiresAt:            o.ExpiresAt.UTC(),
	}
	if o.GrantedBy != (domain.Actor{}) {
		v.GrantedBy = &actorJSON{Type: o.GrantedBy.Type, ID: o.GrantedBy.ID}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("tenants.tenants: custom_limit_override: %w", err)
	}
	return &sql.Null[types.JSON[json.RawMessage]]{V: types.NewJSON(json.RawMessage(raw)), Valid: true}, nil
}

func decodeOverride(col sql.Null[types.JSON[json.RawMessage]]) (*domain.LimitOverride, error) {
	if !col.Valid || len(col.V.Val) == 0 {
		return nil, nil
	}
	var v overrideJSON
	if err := json.Unmarshal(col.V.Val, &v); err != nil {
		return nil, fmt.Errorf("tenants.tenants: custom_limit_override не разбирается: %w", err)
	}
	o := &domain.LimitOverride{
		DeviceLimit:          v.DeviceLimit,
		RulesPerDeviceLimit:  v.RulesPerDeviceLimit,
		UserLimit:            v.UserLimit,
		HistoryRetentionDays: v.HistoryRetentionDays,
		SiteLimit:            v.SiteLimit,
		ReasonCode:           v.ReasonCode,
		ExpiresAt:            v.ExpiresAt.UTC(),
	}
	if v.GrantedBy != nil {
		o.GrantedBy = domain.Actor{Type: v.GrantedBy.Type, ID: v.GrantedBy.ID}
	}
	return o, nil
}

func nullTime(t time.Time) *sql.Null[time.Time] {
	return &sql.Null[time.Time]{V: t.UTC(), Valid: !t.IsZero()}
}

// nullString — пустая строка означает NULL.
func nullString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func fromNull(t sql.Null[time.Time]) time.Time {
	if !t.Valid {
		return time.Time{}
	}
	return t.V.UTC()
}
