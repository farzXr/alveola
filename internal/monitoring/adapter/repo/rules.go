package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/monitoring/adapter/repo/models"
	"alveola/internal/monitoring/app/rules"
	"alveola/internal/monitoring/domain"
	"alveola/internal/platform/pg"
)

// ruleColumns — колонки правила (вставка).
const ruleColumns = `rule_id, tenant_id, device_id, site_id, scope, metric, operator, value, hysteresis_value,
	for_duration_sec, repeat_interval_sec, severity, enabled, created_at, updated_at`

// ruleSelect — колонки правила r и его площадка в области действия
// (effectiveSiteId, R1.3.7: собственная площадка правила площадки либо
// текущая площадка устройства из проекции ds) в порядке scanRule.
const ruleSelect = `r.rule_id, r.tenant_id, r.device_id, r.site_id, r.scope, r.metric, r.operator, r.value,
	r.hysteresis_value, r.for_duration_sec, r.repeat_interval_sec, r.severity, r.enabled, r.created_at, r.updated_at,
	coalesce(r.site_id, ds.site_id)`

// ruleFrom — правило и проекция площадки его устройства.
const ruleFrom = ` FROM rules.rules r LEFT JOIN rules.device_sites ds ON ds.tenant_id = r.tenant_id AND ds.device_id = r.device_id`

// InsertRule добавляет правило (rules.Repository). Организация — из
// самого правила: политика WITH CHECK сверяет её с контекстом
// транзакции, и правило чужой организации не вставится.
func (Repo) InsertRule(ctx context.Context, tx pgx.Tx, r domain.Rule) error {
	forDuration, repeatInterval, err := ruleSeconds(r)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO rules.rules (`+ruleColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		r.ID, r.TenantID, nullUUID(r.DeviceID), nullUUID(r.SiteID), string(r.Scope), string(r.Metric),
		string(r.Operator), r.Value, nullFloat(r.Hysteresis), forDuration, repeatInterval, string(r.Severity),
		r.Enabled, r.CreatedAt.UTC(), r.UpdatedAt.UTC()); err != nil {
		return fmt.Errorf("rules.rules: вставка: %w", err)
	}
	return nil
}

// GetRule — не удалённое правило организации контекста; forUpdate —
// SELECT … FOR UPDATE: параллельное изменение того же правила ждёт, и
// сверка версии не теряет чужого изменения.
func (Repo) GetRule(ctx context.Context, tx pgx.Tx, id uuid.UUID, forUpdate bool) (domain.Rule, error) {
	lock := ""
	if forUpdate {
		// Только строка правила: сторона LEFT JOIN, допускающая NULL,
		// блокировке не подлежит.
		lock = " FOR UPDATE OF r"
	}
	r, err := scanRule(tx.QueryRow(ctx, `
		SELECT `+ruleSelect+ruleFrom+`
		WHERE r.rule_id = $1 AND r.deleted_at IS NULL`+lock, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Rule{}, domain.ErrRuleNotFound
	}
	if err != nil {
		return domain.Rule{}, fmt.Errorf("rules.rules: чтение: %w", err)
	}
	return r, nil
}

// UpdateRule записывает изменяемые поля и updated_at. Уровень,
// устройство и площадка правила не меняются (их нет в
// ThresholdRuleUpdate).
func (Repo) UpdateRule(ctx context.Context, tx pgx.Tx, r domain.Rule) error {
	forDuration, repeatInterval, err := ruleSeconds(r)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE rules.rules
		SET operator = $2, value = $3, hysteresis_value = $4, for_duration_sec = $5, repeat_interval_sec = $6,
		    severity = $7, enabled = $8, updated_at = $9
		WHERE rule_id = $1 AND deleted_at IS NULL`,
		r.ID, string(r.Operator), r.Value, nullFloat(r.Hysteresis), forDuration, repeatInterval,
		string(r.Severity), r.Enabled, r.UpdatedAt.UTC())
	if err != nil {
		return fmt.Errorf("rules.rules: изменение: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrRuleNotFound
	}
	return nil
}

// DeleteRule помечает правило удалённым (мягкое удаление, 06, раздел
// 4.1.1); false — правила нет или оно уже удалено.
func (Repo) DeleteRule(ctx context.Context, tx pgx.Tx, id uuid.UUID, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE rules.rules SET deleted_at = $2, updated_at = $2
		WHERE rule_id = $1 AND deleted_at IS NULL`, id, at.UTC())
	if err != nil {
		return false, fmt.Errorf("rules.rules: удаление: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ResetRuleStates удаляет состояние оценки правила на всех устройствах.
func (Repo) ResetRuleStates(ctx context.Context, tx pgx.Tx, ruleID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM rules.rule_eval_state WHERE rule_id = $1`, ruleID); err != nil {
		return fmt.Errorf("rules.rule_eval_state: сброс правила: %w", err)
	}
	return nil
}

// CountDeviceRules — не удалённые правила устройства (включая
// выключенные: выключенное правило — по-прежнему правило и занимает
// место в квоте).
func (Repo) CountDeviceRules(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (int, error) {
	n, err := models.Rules.Query(
		models.SelectWhere.Rules.DeviceID.EQ(deviceID),
		models.SelectWhere.Rules.DeletedAt.IsNull(),
	).Count(ctx, pg.Bob(tx))
	if err != nil {
		return 0, fmt.Errorf("rules.rules: подсчёт правил устройства: %w", err)
	}
	return int(n), nil
}

// ListRules — правила по фильтру, новые первыми (keyset по rule_id).
// SQL-строкой: условия необязательны. Пустой перечень площадок pgx
// передаёт как NULL, и cardinality(NULL) — NULL, а не 0: без coalesce
// условие отбрасывало бы все строки. Отбор по площадке — по площадке в
// области действия (effectiveSiteId, R1.3.7): правило устройства
// попадает в выборку площадки, на которой устройство сейчас; правило
// нераспределённого устройства (NULL) в отбор по площадкам не попадает
// (FR-10a), если не задан IncludeUnassigned.
func (Repo) ListRules(ctx context.Context, tx pgx.Tx, f rules.ListFilter) ([]domain.Rule, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+ruleSelect+ruleFrom+`
		WHERE r.deleted_at IS NULL
		  AND ($1::uuid IS NULL OR r.rule_id < $1)
		  AND ($2::uuid IS NULL OR r.device_id = $2)
		  AND (coalesce(cardinality($3::uuid[]), 0) = 0 OR coalesce(r.site_id, ds.site_id) = ANY($3)
		       OR ($5 AND coalesce(r.site_id, ds.site_id) IS NULL))
		ORDER BY r.rule_id DESC
		LIMIT $4`, nullUUID(f.Before), nullUUID(f.DeviceID), f.SiteIDs, f.Limit, f.IncludeUnassigned)
	if err != nil {
		return nil, fmt.Errorf("rules.rules: перечень: %w", err)
	}
	defer rows.Close()
	var out []domain.Rule
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, fmt.Errorf("rules.rules: разбор: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rules.rules: чтение перечня: %w", err)
	}
	return out, nil
}

// RuleUsage — всего не удалённых правил организации и наибольшее число
// правил на одном устройстве.
func (Repo) RuleUsage(ctx context.Context, tx pgx.Tx) (total, maxPerDevice int, err error) {
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM rules.rules WHERE deleted_at IS NULL),
		       coalesce((SELECT max(n) FROM (
		           SELECT count(*) AS n FROM rules.rules
		           WHERE deleted_at IS NULL AND device_id IS NOT NULL
		           GROUP BY device_id) per_device), 0)`).
		Scan(&total, &maxPerDevice); err != nil {
		return 0, 0, fmt.Errorf("rules.rules: подсчёт: %w", err)
	}
	return total, maxPerDevice, nil
}

// scanRule разбирает строку колонок ruleSelect.
func scanRule(row pgx.Row) (domain.Rule, error) {
	var (
		r                           domain.Rule
		device, site, effective     sql.Null[uuid.UUID]
		scope, metric, op, severity string
		hysteresis                  sql.Null[float64]
		forDuration, repeatInterval int32
	)
	if err := row.Scan(&r.ID, &r.TenantID, &device, &site, &scope, &metric, &op, &r.Value, &hysteresis,
		&forDuration, &repeatInterval, &severity, &r.Enabled, &r.CreatedAt, &r.UpdatedAt, &effective); err != nil {
		return domain.Rule{}, err
	}
	r.DeviceID, r.SiteID, r.EffectiveSiteID = device.V, site.V, effective.V
	r.Scope, r.Metric, r.Operator, r.Severity = domain.Scope(scope), domain.Metric(metric), domain.Operator(op),
		domain.Severity(severity)
	if hysteresis.Valid {
		h := hysteresis.V
		r.Hysteresis = &h
	}
	r.ForDuration = time.Duration(forDuration) * time.Second
	r.RepeatInterval = time.Duration(repeatInterval) * time.Second
	r.CreatedAt, r.UpdatedAt = r.CreatedAt.UTC(), r.UpdatedAt.UTC()
	return r, nil
}

// ruleSeconds — выдержка и период правила в секундах колонок integer.
func ruleSeconds(r domain.Rule) (forDuration, repeatInterval int32, err error) {
	if forDuration, err = seconds("for_duration_sec", r.ForDuration); err != nil {
		return 0, 0, err
	}
	if repeatInterval, err = seconds("repeat_interval_sec", r.RepeatInterval); err != nil {
		return 0, 0, err
	}
	return forDuration, repeatInterval, nil
}

func nullFloat(v *float64) sql.Null[float64] {
	if v == nil {
		return sql.Null[float64]{}
	}
	return sql.Null[float64]{V: *v, Valid: true}
}

// SetDeviceSite — alerts.AlertRepository (R1.3.7): площадка устройства
// deviceID организации контекста стала siteID (uuid.Nil — откреплено) на
// момент at. Событие старее записанного не применяется — false.
func (Repo) SetDeviceSite(ctx context.Context, tx pgx.Tx, tenantID, deviceID, siteID uuid.UUID, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO rules.device_sites (tenant_id, device_id, site_id, changed_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, device_id) DO UPDATE SET site_id = EXCLUDED.site_id, changed_at = EXCLUDED.changed_at
		WHERE rules.device_sites.changed_at <= EXCLUDED.changed_at`, tenantID, deviceID, nullUUID(siteID), at.UTC())
	if err != nil {
		return false, fmt.Errorf("rules.device_sites: площадка устройства: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// DeleteDeviceSite — alerts.AlertRepository: устройство отвязано от
// организации контекста — проекция его площадки удаляется.
func (Repo) DeleteDeviceSite(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM rules.device_sites WHERE device_id = $1`, deviceID); err != nil {
		return fmt.Errorf("rules.device_sites: удаление: %w", err)
	}
	return nil
}

// MoveOpenAlerts — alerts.AlertRepository: площадка открытых тревог
// устройства (FIRING, ACKNOWLEDGED) — siteID (10c, lifecycle; G2-32).
// Закрытые тревоги сохраняют снимок площадки на момент срабатывания.
func (Repo) MoveOpenAlerts(ctx context.Context, tx pgx.Tx, deviceID, siteID uuid.UUID) (int, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE rules.alerts SET site_id = $2
		WHERE device_id = $1 AND state IN ('FIRING', 'ACKNOWLEDGED') AND site_id IS DISTINCT FROM $2`,
		deviceID, nullUUID(siteID))
	if err != nil {
		return 0, fmt.Errorf("rules.alerts: площадка открытых тревог: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
