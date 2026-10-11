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
	"errors"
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

// ResetDevice удаляет состояние оценки всех правил устройства
// (alerts.StateStore): отвязанное устройство начинает с NORMAL.
func (Repo) ResetDevice(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM rules.rule_eval_state WHERE device_id = $1`, deviceID); err != nil {
		return fmt.Errorf("rules.rule_eval_state: сброс устройства: %w", err)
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
		                          severity, metric, value, threshold, seq, repeat_index, triggered_at, offline_reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		ON CONFLICT (tenant_id, dedup_key) WHERE state IN ('FIRING', 'ACKNOWLEDGED') DO NOTHING`,
		a.ID, a.TenantID, a.DeviceID, nullUUID(a.SiteID), nullUUID(a.RuleID), string(a.Kind), string(a.State),
		a.DedupKey, string(a.Severity), nullString(string(a.Metric)), a.Value, a.Threshold, a.Seq,
		a.RepeatIndex, a.TriggeredAt.UTC(), nullString(string(a.OfflineReason)))
	if err != nil {
		return false, fmt.Errorf("rules.alerts: вставка: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// alertColumns — колонки тревоги в порядке scanAlert.
const alertColumns = `alert_id, tenant_id, device_id, site_id, rule_id, kind, state, dedup_key, severity, metric,
	value, threshold, seq, repeat_index, triggered_at, acknowledged_at, acknowledged_by_user_id, resolved_at, resolution,
	offline_reason, resolved_by_user_id, resolution_comment`

// ListAlerts — тревоги организации контекста по фильтру, новые первыми
// (alertquery.Repository). SQL-строкой: условия необязательны, и
// построитель Bob дал бы тот же текст длиннее. Пустые перечни pgx
// передаёт как NULL — отсюда coalesce у cardinality.
func (Repo) ListAlerts(ctx context.Context, tx pgx.Tx, f alertquery.Filter) ([]domainalerts.Alert, error) {
	states := make([]string, 0, len(f.States))
	for _, st := range f.States {
		states = append(states, string(st))
	}
	kinds := make([]string, 0, len(f.Kinds))
	for _, k := range f.Kinds {
		kinds = append(kinds, string(k))
	}
	rows, err := tx.Query(ctx, `
		SELECT `+alertColumns+`
		FROM rules.alerts
		WHERE tenant_id = `+tenantFromContext+`
		  AND ($1::uuid IS NULL OR alert_id < $1)
		  AND ($2::uuid IS NULL OR device_id = $2)
		  AND (coalesce(cardinality($3::text[]), 0) = 0 OR state = ANY($3))
		  AND (coalesce(cardinality($4::text[]), 0) = 0 OR kind = ANY($4))
		  AND ($5::timestamptz IS NULL OR triggered_at >= $5)
		  AND ($6::timestamptz IS NULL OR triggered_at < $6)
		  AND (coalesce(cardinality($7::uuid[]), 0) = 0 OR site_id = ANY($7) OR ($8 AND site_id IS NULL))
		ORDER BY alert_id DESC
		LIMIT $9`, nullUUID(f.Before), nullUUID(f.DeviceID), states, kinds, nullTime(f.From), nullTime(f.To),
		f.SiteIDs, f.IncludeUnassigned, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("rules.alerts: выборка: %w", err)
	}
	defer rows.Close()
	var out []domainalerts.Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, fmt.Errorf("rules.alerts: разбор: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rules.alerts: чтение: %w", err)
	}
	return out, nil
}

// GetAlert — тревога организации контекста (alertquery.Repository).
func (Repo) GetAlert(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domainalerts.Alert, error) {
	a, err := scanAlert(tx.QueryRow(ctx, `SELECT `+alertColumns+` FROM rules.alerts WHERE alert_id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domainalerts.Alert{}, alertquery.ErrAlertNotFound
	}
	if err != nil {
		return domainalerts.Alert{}, fmt.Errorf("rules.alerts: чтение: %w", err)
	}
	return a, nil
}

// FindOpenByDedupKey — открытая тревога по ключу подавления
// (alerts.AlertRepository); nil — открытой нет. Условие — то же, что у
// частичного индекса alerts_open_dedup_key.
func (Repo) FindOpenByDedupKey(ctx context.Context, tx pgx.Tx, key string) (*domainalerts.Alert, error) {
	a, err := scanAlert(tx.QueryRow(ctx, `
		SELECT `+alertColumns+` FROM rules.alerts
		WHERE dedup_key = $1 AND state IN ('FIRING', 'ACKNOWLEDGED')`, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("rules.alerts: открытая тревога по ключу: %w", err)
	}
	return &a, nil
}

// LockAlert — тревога с блокировкой строки (alerts.AlertRepository).
func (Repo) LockAlert(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domainalerts.Alert, error) {
	a, err := scanAlert(tx.QueryRow(ctx, `SELECT `+alertColumns+` FROM rules.alerts WHERE alert_id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domainalerts.Alert{}, alerts.ErrAlertNotFound
	}
	if err != nil {
		return domainalerts.Alert{}, fmt.Errorf("rules.alerts: блокировка тревоги: %w", err)
	}
	return a, nil
}

// RepeatInterval — период напоминания не удалённого правила
// (alerts.RuleSource); false — правила нет.
func (Repo) RepeatInterval(ctx context.Context, tx pgx.Tx, ruleID uuid.UUID) (time.Duration, bool, error) {
	var sec int32
	err := tx.QueryRow(ctx, `
		SELECT repeat_interval_sec FROM rules.rules WHERE rule_id = $1 AND deleted_at IS NULL`, ruleID).Scan(&sec)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("rules.rules: период напоминания: %w", err)
	}
	return time.Duration(sec) * time.Second, true, nil
}

// LockOpenByRule — открытые тревоги правила с блокировкой строк
// (alerts.AlertRepository).
func (Repo) LockOpenByRule(ctx context.Context, tx pgx.Tx, ruleID uuid.UUID) ([]domainalerts.Alert, error) {
	return lockAlerts(ctx, tx, `rule_id = $1`, ruleID)
}

// LockOpenByDevice — открытые тревоги устройства видов kinds (пусто —
// всех) с блокировкой строк (alerts.AlertRepository).
func (Repo) LockOpenByDevice(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, kinds ...domainalerts.Kind) ([]domainalerts.Alert, error) {
	names := make([]string, 0, len(kinds))
	for _, k := range kinds {
		names = append(names, string(k))
	}
	return lockAlerts(ctx, tx, `device_id = $1 AND (coalesce(cardinality($2::text[]), 0) = 0 OR kind = ANY($2))`,
		deviceID, names)
}

// lockAlerts — открытые тревоги по условию where с блокировкой строк до
// конца транзакции, в порядке идентификаторов (порядок блокировок един
// для всех транзакций — без взаимных блокировок).
func lockAlerts(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]domainalerts.Alert, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+alertColumns+` FROM rules.alerts
		WHERE state IN ('FIRING', 'ACKNOWLEDGED') AND `+where+`
		ORDER BY alert_id
		FOR UPDATE`, args...)
	if err != nil {
		return nil, fmt.Errorf("rules.alerts: блокировка открытых тревог: %w", err)
	}
	defer rows.Close()
	var out []domainalerts.Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, fmt.Errorf("rules.alerts: разбор: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rules.alerts: чтение: %w", err)
	}
	return out, nil
}

// SaveLifecycle записывает состояние тревоги после перехода
// (alerts.AlertRepository): состояние, подтверждение, закрытие с
// основанием (и закрывшим с комментарием у ручного, R1.6.1), номер
// последнего события и номер повтора.
func (Repo) SaveLifecycle(ctx context.Context, tx pgx.Tx, a domainalerts.Alert) error {
	tag, err := tx.Exec(ctx, `
		UPDATE rules.alerts
		SET state = $2, acknowledged_at = $3, acknowledged_by_user_id = $4, resolved_at = $5, resolution = $6,
		    seq = $7, repeat_index = $8, resolved_by_user_id = $9, resolution_comment = $10
		WHERE alert_id = $1`,
		a.ID, string(a.State), nullTime(a.AcknowledgedAt), nullUUID(a.AcknowledgedBy), nullTime(a.ResolvedAt),
		nullString(string(a.Resolution)), a.Seq, a.RepeatIndex, nullUUID(a.ResolvedBy), nullString(a.ResolutionComment))
	if err != nil {
		return fmt.Errorf("rules.alerts: запись состояния: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("rules.alerts: запись состояния: тревога %s не найдена", a.ID)
	}
	return nil
}

// scanAlert разбирает строку колонок alertColumns.
func scanAlert(row pgx.Row) (domainalerts.Alert, error) {
	var (
		a                      domainalerts.Alert
		site, rule, ackBy      sql.Null[uuid.UUID]
		resolvedBy             sql.Null[uuid.UUID]
		kind, state, severity  string
		metric, resolution     sql.Null[string]
		offlineReason, comment sql.Null[string]
		value, threshold       sql.Null[float64]
		acknowledged, resolved sql.Null[time.Time]
	)
	if err := row.Scan(&a.ID, &a.TenantID, &a.DeviceID, &site, &rule, &kind, &state, &a.DedupKey, &severity,
		&metric, &value, &threshold, &a.Seq, &a.RepeatIndex, &a.TriggeredAt, &acknowledged, &ackBy, &resolved,
		&resolution, &offlineReason, &resolvedBy, &comment); err != nil {
		return domainalerts.Alert{}, err
	}
	a.SiteID, a.RuleID, a.AcknowledgedBy = site.V, rule.V, ackBy.V
	a.Kind, a.State, a.Severity = domainalerts.Kind(kind), domainalerts.State(state), domain.Severity(severity)
	a.Metric, a.Value, a.Threshold = domain.Metric(metric.V), value.V, threshold.V
	a.Resolution = domainalerts.Resolution(resolution.V)
	a.OfflineReason = domainalerts.OfflineReason(offlineReason.V)
	a.ResolvedBy, a.ResolutionComment = resolvedBy.V, comment.V
	a.TriggeredAt = a.TriggeredAt.UTC()
	if acknowledged.Valid {
		a.AcknowledgedAt = acknowledged.V.UTC()
	}
	if resolved.Valid {
		a.ResolvedAt = resolved.V.UTC()
	}
	return a, nil
}

func nullTime(t time.Time) sql.Null[time.Time] {
	return sql.Null[time.Time]{V: t.UTC(), Valid: !t.IsZero()}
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

// PurgeTenant — alertquery.Repository: строки организации контекста
// транзакции во всех таблицах схемы rules, зависимые первыми. Политика
// eraser_delete пропускает только строки контекста, условие — тот же
// контекст (второй барьер на случай снятого RLS).
func (Repo) PurgeTenant(ctx context.Context, tx pgx.Tx) (rules, alerts int64, err error) {
	const where = ` WHERE tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid`
	for _, table := range []string{"rules.rule_eval_state", "rules.device_sites", "rules.alerts", "rules.rules"} {
		tag, err := tx.Exec(ctx, `DELETE FROM `+table+where)
		if err != nil {
			return 0, 0, fmt.Errorf("%s: удаление строк организации: %w", table, err)
		}
		switch table {
		case "rules.alerts":
			alerts = tag.RowsAffected()
		case "rules.rules":
			rules = tag.RowsAffected()
		}
	}
	return rules, alerts, nil
}
