// Package lifecycle — шаги жизненного цикла данных телеметрии, которые
// вызывает планировщик (aggregation.proto: «Шаги жизненного цикла данных
// (вызывает планировщик)»). Объём R0.6.5 — UpdateRetention (решение Р-7):
// смена срока хранения существующих показаний при смене тарифа или
// переопределении срока. Удаление данных организации (FR-47) и пересчёт
// агрегатов — R1.
package lifecycle

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/telemetry/aggregation/domain"
	"alveola/internal/telemetry/aggregation/port"
)

// Store — изменение срока хранения в хранилище (adapter/chquery).
type Store interface {
	// UpdateRetention переписывает retention_days строк организации во
	// всех трёх уровнях и запускает пересчёт времени жизни; возвращает
	// число строк показаний со сроком, отличным от нового, и признак
	// запущенного пересчёта (false — менять нечего).
	UpdateRetention(ctx context.Context, tenantID uuid.UUID, days uint16) (int64, bool, error)
}

// Service — шаги жизненного цикла.
type Service struct {
	store Store
}

// New собирает сервис.
func New(store Store) *Service { return &Service{store: store} }

// UpdateRetention — новый срок хранения существующих показаний
// организации (Р-7): без него при понижении тарифа старые строки хранятся
// дольше оплаченного, а при повышении удаляются раньше, чем интерфейс их
// обещает (06-data-contracts.md, раздел 4.4). Операция асинхронна
// (MaterializationStarted) и идемпотентна: повтор с тем же сроком ничего
// не меняет.
func (s *Service) UpdateRetention(ctx context.Context, req port.UpdateRetentionRequest) (port.UpdateRetentionResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.UpdateRetentionResponse{}, apperr.New(apperr.Invalid, "aggregation: не задана организация")
	}
	if !domain.ValidRetention(req.RetentionDays) {
		return port.UpdateRetentionResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/retention_days", Detail: fmt.Sprintf("от 1 до %d суток", domain.MaxRetentionDays), Code: "out_of_range"})
	}
	n, started, err := s.store.UpdateRetention(ctx, req.TenantID, uint16(req.RetentionDays)) // #nosec G115 -- диапазон проверен выше
	if err != nil {
		return port.UpdateRetentionResponse{}, err
	}
	return port.UpdateRetentionResponse{AffectedRows: n, MaterializationStarted: started}, nil
}
