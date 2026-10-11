// Package rules — правила мониторинга (C4 L4 10c/02-rule-manager.puml).
//
// На R0.3 здесь одна операция сквозного скелета — жёстко заданное
// правило: каждому привязанному устройству заводится правило
// «CO₂ > 1000 ppm» (SkeletonRule). Правило создаётся по событию
// device.binding.changed (BOUND), потому что ни создания правил через API
// (CreateRule — R0.7.1), ни пользователей, которые бы их создавали
// (R0.4), ещё нет, а оценка показаний и порождение тревоги должны
// работать на настоящей строке rules.rules: тревога ссылается на правило
// (alerts.rule_id), и данные с первого дня имеют целевую форму. Задача
// R0.7.1 заменяет засев созданием правил пользователем и удаляет эту
// операцию вместе с подпиской monitoring.bindings на засев.
package rules

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/monitoring/domain"
	"alveola/internal/platform/pg"
)

// SkeletonThresholdPPM — порог жёстко заданного правила. 1000 ppm —
// граница категории «Вредно для чувствительных групп» шкалы индекса
// (06-data-contracts.md, раздел 5.3: CO₂ [1000, 1400) → 100–150) и
// граница классов помещений ГОСТ 30494-2011 и EN 16798-1 (там же, 5.5).
const SkeletonThresholdPPM = 1000

// skeletonNamespace — пространство имён идентификаторов правил засева.
var skeletonNamespace = uuid.MustParse("3b8f1d6e-2a47-4c59-9e1b-7d0c5a6f8e21")

// SkeletonRule — жёстко заданное правило устройства deviceID организации
// tenantID. Идентификатор детерминирован (UUIDv5 от организации и
// устройства): повторная доставка события привязки не создаёт второго
// правила, а при привязке к другой организации получается другое
// правило другой организации.
//
// Выдержка 0 — срабатывание по первому показанию выше порога
// (ветвь нулевой выдержки, 10c/07): сквозная задержка «показание →
// тревога» измеряется без поправки на выдержку (R0.3.8). Напоминание —
// умолчание контракта, 900 с (исполняет R0.7.4). Гистерезис не задан —
// умолчание по оператору, 950 ppm.
func SkeletonRule(tenantID, deviceID uuid.UUID) domain.Rule {
	return domain.Rule{
		ID:             uuid.NewSHA1(skeletonNamespace, []byte(tenantID.String()+":"+deviceID.String())),
		TenantID:       tenantID,
		Scope:          domain.ScopeDevice,
		DeviceID:       deviceID,
		Metric:         domain.MetricCO2PPM,
		Operator:       domain.OperatorGT,
		Value:          SkeletonThresholdPPM,
		ForDuration:    0,
		RepeatInterval: 900 * time.Second,
		Severity:       domain.SeverityWarning,
		Enabled:        true,
	}
}

// Repository — запись правил (исходящий порт; реализация —
// internal/monitoring/adapter/repo).
type Repository interface {
	// InsertIfAbsent добавляет правило; false — правило с этим
	// идентификатором уже есть.
	InsertIfAbsent(ctx context.Context, tx pgx.Tx, r domain.Rule) (bool, error)
}

// Service — правила.
type Service struct {
	pool *pg.Pool
	repo Repository
}

// New возвращает сервис.
func New(pool *pg.Pool, repo Repository) *Service {
	return &Service{pool: pool, repo: repo}
}

// EnsureSkeletonRule заводит жёстко заданное правило устройству,
// привязанному к организации tenantID. Повторный вызов ничего не меняет.
func (s *Service) EnsureSkeletonRule(ctx context.Context, tenantID, deviceID uuid.UUID) (bool, error) {
	var created bool
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) (err error) {
		created, err = s.repo.InsertIfAbsent(ctx, tx, SkeletonRule(tenantID, deviceID))
		return err
	})
	if err != nil {
		return false, fmt.Errorf("monitoring: правило устройства: %w", err)
	}
	return created, nil
}
