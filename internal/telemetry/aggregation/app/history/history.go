// Package history — история показаний устройства с выбором разрешения
// (FR-25, US-902; C4 L4 10i: Retention Guard 03, Resolution Selector 04,
// Query Builder 05, AQI Version Handler 07).
package history

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/telemetry/aggregation/domain"
	"alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// Reader — чтение истории из хранилища (adapter/chquery). Предикат по
// организации — обязанность реализации, у каждого запроса есть LIMIT.
type Reader interface {
	// Raw — сырые показания [from, to) по возрастанию времени, не больше
	// limit.
	Raw(ctx context.Context, tenantID, deviceID uuid.UUID, from, to time.Time, limit int) ([]domain.RawPoint, error)
	// CountRaw — число сырых показаний [from, to).
	CountRaw(ctx context.Context, tenantID, deviceID uuid.UUID, from, to time.Time) (int64, error)
	// Aggregated — агрегаты разрешения res, интервалы которых начинаются в
	// [from, to), по возрастанию начала и версии методики, не больше limit.
	Aggregated(ctx context.Context, tenantID, deviceID uuid.UUID, res domain.Resolution, from, to time.Time,
		limit int) ([]domain.AggregatePoint, error)
}

// retentionCacheTTL — срок запомненного срока хранения организации (10i/03,
// cacheRule: срок меняется при смене тарифа — раз в месяцы, а запрос к
// Tenant Management на каждое открытие графика — лишнее звено).
const retentionCacheTTL = 5 * time.Minute

// Plans — используемая часть порта Tenant Management: в монолите —
// прикладной сервис, в выделенном сервисе — gRPC-клиент (R2.5.3).
type Plans interface {
	GetPlanLimits(ctx context.Context, req tenantport.GetPlanLimitsRequest) (tenantport.GetPlanLimitsResponse, error)
}

// Service — история показаний.
type Service struct {
	reader  Reader
	tenants Plans
	clock   clock.Clock

	mu    sync.Mutex
	cache map[uuid.UUID]retentionEntry
}

type retentionEntry struct {
	days    int32
	expires time.Time
}

// New собирает сервис. tenants — источник срока хранения тарифа
// организации (10i/03, PlanLookup: эффективные пределы с расширением).
func New(reader Reader, tenants Plans, clk clock.Clock) *Service {
	if clk == nil {
		clk = clock.System{}
	}
	return &Service{reader: reader, tenants: tenants, clock: clk, cache: map[uuid.UUID]retentionEntry{}}
}

// GetHistory возвращает историю устройства req.DeviceID.
//
// Порядок (10i): срок хранения → горизонт и доступное начало окна (03) →
// проверка окна и числа точек без молчаливого понижения разрешения (04)
// → чтение (05, 06) → версии методики и признак сравнимости (07).
func (s *Service) GetHistory(ctx context.Context, req port.GetHistoryRequest) (port.GetHistoryResponse, error) {
	if req.TenantID == uuid.Nil || req.DeviceID == uuid.Nil {
		return port.GetHistoryResponse{}, apperr.New(apperr.Invalid, "aggregation: не заданы организация или устройство")
	}
	from, to := req.Range.From.UTC(), req.Range.To.UTC()
	if !from.Before(to) {
		return port.GetHistoryResponse{}, apperr.Explained(apperr.BadRequest, errors.New("aggregation: пустое окно"),
			"Начало периода должно быть раньше конца.")
	}
	maxPoints := int(req.MaxPoints)
	if maxPoints == 0 {
		maxPoints = domain.DefaultMaxPoints
	}
	if maxPoints < 1 || maxPoints > domain.MaxMaxPoints {
		return port.GetHistoryResponse{}, apperr.Explained(apperr.BadRequest, errors.New("aggregation: maxPoints вне диапазона"),
			fmt.Sprintf("maxPoints — от 1 до %d.", domain.MaxMaxPoints))
	}
	res := req.Resolution
	if res != domain.ResolutionRaw && res != domain.ResolutionHour && res != domain.ResolutionDay {
		return port.GetHistoryResponse{}, apperr.Explained(apperr.BadRequest, errors.New("aggregation: неизвестное разрешение"),
			"Разрешение — raw, hour или day.")
	}

	days, err := s.retentionDays(ctx, req.TenantID)
	if err != nil {
		return port.GetHistoryResponse{}, err
	}
	// Горизонт — от одного момента на весь запрос (10k/04, singlePointRule
	// — тот же принцип): данные старше ещё могут лежать в ClickHouse до
	// слияния частей, но по тарифу недоступны (10i/03: «без этого
	// ограничения клиент мог бы их прочитать»).
	horizon := s.clock.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)
	effective := from
	clamped := false
	if effective.Before(horizon) {
		effective, clamped = horizon, true
	}
	if err := domain.CheckWindow(res, from, to, effective, maxPoints); err != nil {
		return port.GetHistoryResponse{}, tooWide(err)
	}

	out := port.GetHistoryResponse{DeviceID: req.DeviceID, Resolution: res}
	var versions []int32
	if effective.Before(to) {
		switch res {
		case domain.ResolutionRaw:
			points, err := s.reader.Raw(ctx, req.TenantID, req.DeviceID, effective, to, maxPoints+1)
			if err != nil {
				return port.GetHistoryResponse{}, err
			}
			if len(points) > maxPoints {
				n, err := s.reader.CountRaw(ctx, req.TenantID, req.DeviceID, effective, to)
				if err != nil {
					return port.GetHistoryResponse{}, err
				}
				return port.GetHistoryResponse{}, tooWide(domain.TooManyRawPoints(to.Sub(effective), n, maxPoints))
			}
			out.Raw = points
			for _, p := range points {
				versions = append(versions, p.AQIFormulaVersion)
			}
		case domain.ResolutionHour, domain.ResolutionDay:
			points, err := s.reader.Aggregated(ctx, req.TenantID, req.DeviceID, res, effective, to, maxPoints+1)
			if err != nil {
				return port.GetHistoryResponse{}, err
			}
			if len(points) > maxPoints {
				// Интервалов в окне не больше maxPoints (CheckWindow), но
				// интервал смены методики даёт две точки — по одной на
				// версию (06, раздел 4.4).
				return port.GetHistoryResponse{}, tooWide(&domain.WindowTooWide{Requested: res,
					Allowed: domain.ResolutionDay, MaxWindow: domain.MaxWindow(res, maxPoints-1)})
			}
			out.Aggregated = points
			for _, p := range points {
				versions = append(versions, p.AQIFormulaVersion)
			}
		}
	}
	out.AQIFormulaVersions = domain.FormulaVersions(versions)
	out.Comparable = len(out.AQIFormulaVersions) <= 1
	// Доступное начало — если окно начинается раньше горизонта и при
	// любом пустом ответе: пустой ряд без него неотличим от «показаний не
	// было» (FR-25, TC-FR25-02).
	if clamped || (len(out.Raw) == 0 && len(out.Aggregated) == 0) {
		out.AvailableFrom = horizon
	}
	return out, nil
}

// retentionDays — эффективный срок хранения тарифа организации с
// запоминанием на retentionCacheTTL.
func (s *Service) retentionDays(ctx context.Context, tenantID uuid.UUID) (int32, error) {
	now := s.clock.Now()
	s.mu.Lock()
	e, ok := s.cache[tenantID]
	s.mu.Unlock()
	if ok && now.Before(e.expires) {
		return e.days, nil
	}
	limits, err := s.tenants.GetPlanLimits(ctx, tenantport.GetPlanLimitsRequest{TenantID: tenantID})
	if err != nil {
		return 0, fmt.Errorf("aggregation: срок хранения организации: %w", err)
	}
	s.mu.Lock()
	s.cache[tenantID] = retentionEntry{days: limits.HistoryRetentionDays, expires: now.Add(retentionCacheTTL)}
	s.mu.Unlock()
	return limits.HistoryRetentionDays, nil
}

// tooWide — отказ по окну в ошибке с допустимым окном для Gateway
// (apperr.Window) и пояснением для человека.
func tooWide(err error) error {
	var w *domain.WindowTooWide
	if !errors.As(err, &w) {
		return err
	}
	allowed := strings.ToLower(string(w.Allowed))
	return apperr.TooWide(apperr.Window{AllowedResolution: allowed, MaxWindow: w.MaxWindow}, err,
		fmt.Sprintf("Для разрешения %s окно не шире %s; для запрошенного окна допустимо разрешение %s.",
			strings.ToLower(string(w.Requested)), humanize(w.MaxWindow), allowed))
}

// humanize — ширина окна для пояснения: сутки либо часы и минуты.
func humanize(d time.Duration) string {
	if d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%d сут.", int(d/(24*time.Hour)))
	}
	return d.Truncate(time.Minute).String()
}
