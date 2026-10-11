// Package repo — исходящие адаптеры модуля monitoring к PostgreSQL
// (схема rules; C4 L4 10c/08-rule-state-store.puml,
// 10c/12-alert-repository.puml). Модели Bob в models/ и dberrors/
// порождает make gen-db.
//
// Все методы работают в транзакции вызывающего с контекстом организации
// (InTenantTx): организация аргументом не передаётся, а берётся из
// контекста транзакции — колонка tenant_id новой строки заполняется
// current_setting('app.tenant_id'), и политика WITH CHECK сверяет её с
// тем же контекстом (10c/08, StateStore).
package repo

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/monitoring/adapter/repo/models"
	"alveola/internal/monitoring/app/alertquery"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/app/rules"
	"alveola/internal/monitoring/domain"
	domainalerts "alveola/internal/monitoring/domain/alerts"
	"alveola/internal/monitoring/domain/eval"
	"alveola/internal/platform/pg"
)

// tenantFromContext — организация транзакции в тексте запроса: тот же
// предикат, что у политики tenant_isolation.
const tenantFromContext = `NULLIF(current_setting('app.tenant_id', true), '')::uuid`

// Repo реализует исходящие порты прикладных сервисов модуля.
type Repo struct{}

var (
	_ alerts.RuleSource      = Repo{}
	_ alerts.StateStore      = Repo{}
	_ alerts.AlertRepository = Repo{}
	_ rules.Repository       = Repo{}
	_ alertquery.Repository  = Repo{}
)

// New возвращает репозиторий.
func New() Repo { return Repo{} }

// DeviceRules — действующие правила уровня устройства deviceID (не
// удалённые; выключенные отбрасывает оценка, чтобы их состояние не
// терялось при выключении).
func (Repo) DeviceRules(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) ([]domain.Rule, error) {
	rows, err := models.Rules.Query(
		models.SelectWhere.Rules.DeviceID.EQ(deviceID),
		models.SelectWhere.Rules.Scope.EQ(string(domain.ScopeDevice)),
		models.SelectWhere.Rules.DeletedAt.IsNull(),
	).All(ctx, pg.Bob(tx))
	if err != nil {
		return nil, fmt.Errorf("rules.rules: правила устройства: %w", err)
	}
	out := make([]domain.Rule, 0, len(rows))
	for _, r := range rows {
		rule := domain.Rule{
			ID:             r.RuleID,
			TenantID:       r.TenantID,
			Scope:          domain.Scope(r.Scope),
			DeviceID:       r.DeviceID.V,
			SiteID:         r.SiteID.V,
			Metric:         domain.Metric(r.Metric),
			Operator:       domain.Operator(r.Operator),
			Value:          r.Value,
			ForDuration:    time.Duration(r.ForDurationSec) * time.Second,
			RepeatInterval: time.Duration(r.RepeatIntervalSec) * time.Second,
			Severity:       domain.Severity(r.Severity),
			Enabled:        r.Enabled,
		}
		if r.HysteresisValue.Valid {
			h := r.HysteresisValue.V
			rule.Hysteresis = &h
		}
		out = append(out, rule)
	}
	return out, nil
}

// InsertIfAbsent добавляет правило; false — правило с тем же
// идентификатором уже есть.
func (Repo) InsertIfAbsent(ctx context.Context, tx pgx.Tx, r domain.Rule) (bool, error) {
	var hysteresis sql.Null[float64]
	if r.Hysteresis != nil {
		hysteresis = sql.Null[float64]{V: *r.Hysteresis, Valid: true}
	}
	forDuration, err := seconds("for_duration_sec", r.ForDuration)
	if err != nil {
		return false, err
	}
	repeatInterval, err := seconds("repeat_interval_sec", r.RepeatInterval)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO rules.rules (rule_id, tenant_id, device_id, site_id, scope, metric, operator, value,
		                         hysteresis_value, for_duration_sec, repeat_interval_sec, severity, enabled)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (rule_id) DO NOTHING`,
		r.ID, r.TenantID, nullUUID(r.DeviceID), nullUUID(r.SiteID), string(r.Scope), string(r.Metric),
		string(r.Operator), r.Value, hysteresis, forDuration, repeatInterval, string(r.Severity), r.Enabled)
	if err != nil {
		return false, fmt.Errorf("rules.rules: вставка: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// LoadBatch — состояния оценки всех правил устройства одним запросом
// (10c/08, batchLoad).
func (Repo) LoadBatch(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (map[uuid.UUID]eval.State, error) {
	rows, err := models.RuleEvalStates.Query(
		models.SelectWhere.RuleEvalStates.DeviceID.EQ(deviceID),
	).All(ctx, pg.Bob(tx))
	if err != nil {
		return nil, fmt.Errorf("rules.rule_eval_state: чтение: %w", err)
	}
	out := make(map[uuid.UUID]eval.State, len(rows))
	for _, r := range rows {
		out[r.RuleID] = eval.State{Phase: eval.Phase(r.Phase), SinceAt: r.SinceAt.UTC()}
	}
	return out, nil
}

// Save записывает состояние вставкой с обновлением при конфликте: чтение
// с последующей вставкой давало бы нарушение ключа при повторной
// обработке показания (10c/08, saveIsUpsert).
func (Repo) Save(ctx context.Context, tx pgx.Tx, ruleID, deviceID uuid.UUID, st eval.State, at time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO rules.rule_eval_state (tenant_id, rule_id, device_id, phase, since_at, updated_at)
		VALUES (`+tenantFromContext+`, $1, $2, $3, $4, $5)
		ON CONFLICT (tenant_id, rule_id, device_id)
		DO UPDATE SET phase = EXCLUDED.phase, since_at = EXCLUDED.since_at, updated_at = EXCLUDED.updated_at`,
		ruleID, deviceID, string(st.Phase), st.SinceAt.UTC(), at.UTC())
	if err != nil {
		return fmt.Errorf("rules.rule_eval_state: запись: %w", err)
	}
	return nil
}

// Reset удаляет состояние: отсутствие строки и есть NORMAL (10c/08).
func (Repo) Reset(ctx context.Context, tx pgx.Tx, ruleID, deviceID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM rules.rule_eval_state WHERE rule_id = $1 AND device_id = $2`, ruleID, deviceID); err != nil {
		return fmt.Errorf("rules.rule_eval_state: сброс: %w", err)
	}
	return nil
}

// NextSeq — следующий номер события тревоги (rules.alert_event_seq).
func (Repo) NextSeq(ctx context.Context, tx pgx.Tx) (int64, error) {
	var seq int64
	if err := tx.QueryRow(ctx, `SELECT nextval('rules.alert_event_seq')`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("rules.alert_event_seq: %w", err)
	}
	return seq, nil
}

// InsertOpen добавляет открытую тревогу. Конфликт по частичному
// уникальному индексу alerts_open_dedup_key — уже есть открытая тревога
// с тем же ключом подавления: вставка не выполняется, false (Р-4;
// 06-data-contracts.md, раздел 4.1.1).
func (Repo) InsertOpen(ctx context.Context, tx pgx.Tx, a domainalerts.Alert) (bool, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO rules.alerts (alert_id, tenant_id, device_id, site_id, rule_id, kind, state, dedup_key,
		                          severity, metric, value, threshold, seq, repeat_index, triggered_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (tenant_id, dedup_key) WHERE state IN ('FIRING', 'ACKNOWLEDGED') DO NOTHING`,
		a.ID, a.TenantID, a.DeviceID, nullUUID(a.SiteID), nullUUID(a.RuleID), string(a.Kind), string(a.State),
		a.DedupKey, string(a.Severity), nullString(string(a.Metric)), a.Value, a.Threshold, a.Seq,
		a.RepeatIndex, a.TriggeredAt.UTC())
	if err != nil {
		return false, fmt.Errorf("rules.alerts: вставка: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ListAlerts — тревоги организации контекста после after в порядке
// идентификаторов (alertquery.Repository). SQL-строкой: условия
// необязательны, и построитель Bob дал бы тот же текст длиннее.
func (Repo) ListAlerts(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, states []domainalerts.State, after uuid.UUID,
	limit int) ([]domainalerts.Alert, error) {
	names := make([]string, 0, len(states))
	for _, st := range states {
		names = append(names, string(st))
	}
	rows, err := tx.Query(ctx, `
		SELECT alert_id, tenant_id, device_id, site_id, rule_id, kind, state, dedup_key, severity, metric,
		       value, threshold, seq, repeat_index, triggered_at
		FROM rules.alerts
		WHERE tenant_id = `+tenantFromContext+`
		  AND alert_id > $1
		  AND ($2::uuid IS NULL OR device_id = $2)
		  AND (cardinality($3::text[]) = 0 OR state = ANY($3))
		ORDER BY alert_id
		LIMIT $4`, after, nullUUID(deviceID), names, limit)
	if err != nil {
		return nil, fmt.Errorf("rules.alerts: выборка: %w", err)
	}
	defer rows.Close()
	var out []domainalerts.Alert
	for rows.Next() {
		var (
			a                     domainalerts.Alert
			site, rule            sql.Null[uuid.UUID]
			kind, state, severity string
			metric                sql.Null[string]
			value, threshold      sql.Null[float64]
		)
		if err := rows.Scan(&a.ID, &a.TenantID, &a.DeviceID, &site, &rule, &kind, &state, &a.DedupKey, &severity,
			&metric, &value, &threshold, &a.Seq, &a.RepeatIndex, &a.TriggeredAt); err != nil {
			return nil, fmt.Errorf("rules.alerts: разбор: %w", err)
		}
		a.SiteID, a.RuleID = site.V, rule.V
		a.Kind, a.State, a.Severity = domainalerts.Kind(kind), domainalerts.State(state), domain.Severity(severity)
		a.Metric, a.Value, a.Threshold = domain.Metric(metric.V), value.V, threshold.V
		a.TriggeredAt = a.TriggeredAt.UTC()
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rules.alerts: чтение: %w", err)
	}
	return out, nil
}

// seconds — длительность в целых секундах колонки integer.
func seconds(column string, d time.Duration) (int32, error) {
	s := int64(d / time.Second)
	if s < 0 || s > math.MaxInt32 {
		return 0, fmt.Errorf("rules.rules: %s вне диапазона", column)
	}
	return int32(s), nil
}

func nullUUID(id uuid.UUID) sql.Null[uuid.UUID] {
	return sql.Null[uuid.UUID]{V: id, Valid: id != uuid.Nil}
}

func nullString(s string) sql.Null[string] {
	return sql.Null[string]{V: s, Valid: s != ""}
}
