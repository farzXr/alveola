package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Сводка состояния платформы (FR-36, US-803; admin.proto: GetPlatformStatus,
// RecordPlatformAlert; C4 L4 10j/09). Технические инциденты платформы — не
// тревоги клиентов (10j/09, twoKindsOfAlerts): другой тип, другое
// хранилище, другие получатели.

// IncidentSource — откуда инцидент.
type IncidentSource string

// Источники инцидента.
const (
	// SourceAlert — оповещение Prometheus, доставленное Alertmanager.
	SourceAlert IncidentSource = "ALERT"
	// SourceManual — объявлен дежурным (alveola status incident open):
	// подозрение на нарушение изоляции, отказ внешнего провайдера и прочее,
	// у чего нет оповещения (13-runbook.md, 4.4, 4.5, 4.27).
	SourceManual IncidentSource = "MANUAL"
)

// Severity — уровень серьёзности инцидента (04-sla.md, раздел 4.1);
// значения — PlatformStatus.incidents.severity контракта в верхнем регистре.
type Severity string

// Уровни серьёзности.
const (
	SeveritySev1 Severity = "SEV1"
	SeveritySev2 Severity = "SEV2"
	SeveritySev3 Severity = "SEV3"
)

// Impact — влияние инцидента на клиентов.
type Impact string

// Влияние.
const (
	// ImpactOutage — платформа недоступна: время инцидента — простой,
	// состояние — majorOutage.
	ImpactOutage Impact = "OUTAGE"
	// ImpactDegraded — платформа работает с деградацией (задержка тревог
	// и оповещений, потеря части показаний): состояние degraded, в простой
	// не засчитывается.
	ImpactDegraded Impact = "DEGRADED"
)

// State — alveola.admin.v1.PlatformState без префикса.
type State string

// Состояния платформы.
const (
	StateOperational State = "OPERATIONAL"
	StateDegraded    State = "DEGRADED"
	StateMajorOutage State = "MAJOR_OUTAGE"
	StateMaintenance State = "MAINTENANCE"
)

// Ошибки сводки.
var (
	ErrIncidentNotFound = errors.New("admin: инцидента нет")
	ErrWindowNotFound   = errors.New("admin: окна обслуживания нет")
	ErrInvalidIncident  = errors.New("admin: недопустимый инцидент")
	ErrInvalidWindow    = errors.New("admin: недопустимое окно обслуживания")
)

// MaxSummary — длина текста инцидента и описания окна.
const MaxSummary = 500

// Incident — инцидент платформы.
type Incident struct {
	ID        uuid.UUID
	Source    IncidentSource
	AlertKey  string
	AlertName string
	Severity  Severity
	Impact    Impact
	Summary   string
	StartedAt time.Time
	// ResolvedAt — nil, пока инцидент открыт.
	ResolvedAt *time.Time
}

// Open — инцидент не завершён.
func (i Incident) Open() bool { return i.ResolvedAt == nil }

// ParseSeverity — уровень из строки контракта или командной строки
// (sev1 либо SEV1).
func ParseSeverity(s string) (Severity, error) {
	v := Severity(strings.ToUpper(strings.TrimSpace(s)))
	if v != SeveritySev1 && v != SeveritySev2 && v != SeveritySev3 {
		return "", fmt.Errorf("%w: уровень %q (sev1, sev2, sev3)", ErrInvalidIncident, s)
	}
	return v, nil
}

// ParseImpact — влияние из метки status_page правила Prometheus либо
// командной строки (outage, degraded).
func ParseImpact(s string) (Impact, error) {
	v := Impact(strings.ToUpper(strings.TrimSpace(s)))
	if v != ImpactOutage && v != ImpactDegraded {
		return "", fmt.Errorf("%w: влияние %q (outage, degraded)", ErrInvalidIncident, s)
	}
	return v, nil
}

// DefaultSeverity — уровень по влиянию, если правило его не задало:
// недоступность платформы — Sev-1, деградация — Sev-2 (04-sla.md,
// раздел 4.1).
func DefaultSeverity(impact Impact) Severity {
	if impact == ImpactOutage {
		return SeveritySev1
	}
	return SeveritySev2
}

// DefaultSummary — текст для клиентов, если правило не задало аннотацию
// public_summary: технические подробности оповещения клиенту не
// показываются.
func DefaultSummary(impact Impact) string {
	if impact == ImpactOutage {
		return "Платформа недоступна. Ведутся работы по восстановлению."
	}
	return "Часть функций платформы работает с задержкой. Ведутся работы по восстановлению."
}

// CheckSummary — текст для клиентов: непустой, не длиннее MaxSummary.
func CheckSummary(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || len([]rune(s)) > MaxSummary {
		return "", fmt.Errorf("%w: текст от 1 до %d символов", ErrInvalidIncident, MaxSummary)
	}
	return s, nil
}

// MaintenanceWindow — окно планового обслуживания.
type MaintenanceWindow struct {
	ID                        uuid.UUID
	From, To                  time.Time
	Description               string
	CriticalDeliveryPreserved bool
	AnnouncedAt               time.Time
	// CancelledAt — окно отменено: в сводке и в расчёте не участвует.
	CancelledAt *time.Time
}

// Active — окно идёт в момент now.
func (w MaintenanceWindow) Active(now time.Time) bool {
	return w.CancelledAt == nil && !now.Before(w.From) && now.Before(w.To)
}

// Условия, при которых плановое обслуживание не засчитывается как простой
// (04-sla.md, раздел 3.1; 13-runbook.md, раздел 5).
const (
	// MaintenanceNotice — уведомление заранее.
	MaintenanceNotice = 72 * time.Hour
	// MaintenanceMonthlyLimit — суммарно за календарный месяц; превышение
	// засчитывается как простой.
	MaintenanceMonthlyLimit = 4 * time.Hour
	// MaintenanceFromHour, MaintenanceToHour — окно 02:00–06:00 по
	// московскому времени.
	MaintenanceFromHour = 2
	MaintenanceToHour   = 6
)

// msk — московское время (04-sla.md: «по московскому времени»). Смещение
// постоянное с 2014 года; фиксированная зона не требует базы tzdata в
// образе distroless.
var msk = time.FixedZone("MSK", 3*60*60)

// NewMaintenanceWindow проверяет объявляемое окно: начало раньше конца,
// не длиннее месячного предела (окно длиннее заведомо засчитывается как
// простой и объявляться так не должно), описание. Соблюдение остальных
// условий SLA (уведомление за 72 часа, окно 02:00–06:00 МСК, сохранение
// доставки) не запрещает объявление, а решает, засчитывается ли окно в
// простой (Exempt).
func NewMaintenanceWindow(id uuid.UUID, from, to time.Time, description string, preserved bool, announcedAt time.Time) (MaintenanceWindow, error) {
	if !to.After(from) {
		return MaintenanceWindow{}, fmt.Errorf("%w: конец окна не позже начала", ErrInvalidWindow)
	}
	if to.Sub(from) > MaintenanceMonthlyLimit {
		return MaintenanceWindow{}, fmt.Errorf("%w: окно длиннее %s", ErrInvalidWindow, MaintenanceMonthlyLimit)
	}
	d := strings.TrimSpace(description)
	if d == "" || len([]rune(d)) > MaxSummary {
		return MaintenanceWindow{}, fmt.Errorf("%w: описание от 1 до %d символов", ErrInvalidWindow, MaxSummary)
	}
	return MaintenanceWindow{ID: id, From: from.UTC(), To: to.UTC(), Description: d,
		CriticalDeliveryPreserved: preserved, AnnouncedAt: announcedAt.UTC()}, nil
}

// Exempt — окно отвечает условиям, при которых обслуживание не
// засчитывается как простой (кроме месячного предела — его учитывает
// Assess по всем окнам месяца): доставка критических оповещений
// сохраняется, объявлено не позднее чем за 72 часа, целиком в 02:00–06:00
// МСК одних суток.
func (w MaintenanceWindow) Exempt() bool {
	if w.CancelledAt != nil || !w.CriticalDeliveryPreserved || w.From.Sub(w.AnnouncedAt) < MaintenanceNotice {
		return false
	}
	from, to := w.From.In(msk), w.To.In(msk)
	day := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, msk)
	return !from.Before(day.Add(MaintenanceFromHour*time.Hour)) && !to.After(day.Add(MaintenanceToHour*time.Hour))
}

// MonthStart — начало календарного месяца МСК, в который попадает t.
func MonthStart(t time.Time) time.Time {
	m := t.In(msk)
	return time.Date(m.Year(), m.Month(), 1, 0, 0, 0, 0, msk).UTC()
}

// AvailabilityWindow — окно фактической доступности (PlatformStatus.availability30d).
const AvailabilityWindow = 30 * 24 * time.Hour

// Assessment — состояние и доступность платформы на момент оценки.
type Assessment struct {
	State State
	// Availability30d — доля времени без простоя за 30 суток до момента
	// оценки: 1 − простой / 30 суток.
	Availability30d float64
	// Downtime — простой за 30 суток.
	Downtime time.Duration
}

// Assess — состояние и фактическая доступность платформы.
//
// Состояние: открытый инцидент с недоступностью — majorOutage (клиент
// должен знать, что платформа недоступна, и во время обслуживания); иначе
// идущее окно обслуживания — maintenance; иначе любой открытый инцидент —
// degraded; иначе operational.
//
// Простой — объединение интервалов инцидентов OUTAGE (открытый — до now) в
// пределах 30 суток за вычетом окон обслуживания, которые не
// засчитываются (Exempt, суммарно не больше 4 часов за календарный месяц
// МСК — по порядку окон; остаток окна сверх предела засчитывается).
// Деградация в простой не входит: SLA меряет доступность, а задержки —
// своими показателями (04-sla.md, раздел 3).
func Assess(now time.Time, incidents []Incident, windows []MaintenanceWindow) Assessment {
	state := StateOperational
	outageOpen, anyOpen := false, false
	var outages []interval
	from := now.Add(-AvailabilityWindow)
	for _, i := range incidents {
		if i.Open() {
			anyOpen = true
			outageOpen = outageOpen || i.Impact == ImpactOutage
		}
		if i.Impact != ImpactOutage {
			continue
		}
		end := now
		if i.ResolvedAt != nil && i.ResolvedAt.Before(now) {
			end = *i.ResolvedAt
		}
		outages = append(outages, interval{i.StartedAt, end})
	}
	maintenance := false
	for _, w := range windows {
		maintenance = maintenance || w.Active(now)
	}
	switch {
	case outageOpen:
		state = StateMajorOutage
	case maintenance:
		state = StateMaintenance
	case anyOpen:
		state = StateDegraded
	}

	down := measure(subtract(clip(union(outages), from, now), exempt(windows)))
	return Assessment{
		State:           state,
		Availability30d: 1 - float64(down)/float64(AvailabilityWindow),
		Downtime:        down,
	}
}

// interval — полуоткрытый интервал [from, to).
type interval struct{ from, to time.Time }

// union — объединение пересекающихся и смежных интервалов, по порядку.
func union(in []interval) []interval {
	in = slices.Clone(in)
	slices.SortFunc(in, func(a, b interval) int { return a.from.Compare(b.from) })
	var out []interval
	for _, iv := range in {
		if !iv.to.After(iv.from) {
			continue
		}
		if n := len(out); n > 0 && !iv.from.After(out[n-1].to) {
			if iv.to.After(out[n-1].to) {
				out[n-1].to = iv.to
			}
			continue
		}
		out = append(out, iv)
	}
	return out
}

// clip — части интервалов внутри [from, to).
func clip(in []interval, from, to time.Time) []interval {
	var out []interval
	for _, iv := range in {
		if iv.from.Before(from) {
			iv.from = from
		}
		if iv.to.After(to) {
			iv.to = to
		}
		if iv.to.After(iv.from) {
			out = append(out, iv)
		}
	}
	return out
}

// subtract — части интервалов a вне интервалов b (оба — объединения).
func subtract(a, b []interval) []interval {
	var out []interval
	for _, iv := range a {
		parts := []interval{iv}
		for _, cut := range b {
			var next []interval
			for _, p := range parts {
				if !cut.from.Before(p.to) || !cut.to.After(p.from) {
					next = append(next, p)
					continue
				}
				if cut.from.After(p.from) {
					next = append(next, interval{p.from, cut.from})
				}
				if cut.to.Before(p.to) {
					next = append(next, interval{cut.to, p.to})
				}
			}
			parts = next
		}
		out = append(out, parts...)
	}
	return out
}

func measure(in []interval) time.Duration {
	var d time.Duration
	for _, iv := range in {
		d += iv.to.Sub(iv.from)
	}
	return d
}

// exempt — интервалы окон, которые не засчитываются в простой: окна Exempt
// по порядку начала, пока суммарная длительность в календарном месяце МСК
// не превысит MaintenanceMonthlyLimit; часть окна сверх предела —
// засчитывается.
func exempt(windows []MaintenanceWindow) []interval {
	var ok []MaintenanceWindow
	for _, w := range windows {
		if w.Exempt() {
			ok = append(ok, w)
		}
	}
	slices.SortFunc(ok, func(a, b MaintenanceWindow) int { return a.From.Compare(b.From) })
	used := map[string]time.Duration{}
	var out []interval
	for _, w := range ok {
		month := w.From.In(msk).Format("2006-01")
		left := MaintenanceMonthlyLimit - used[month]
		if left <= 0 {
			continue
		}
		to := w.To
		if w.To.Sub(w.From) > left {
			to = w.From.Add(left)
		}
		used[month] += to.Sub(w.From)
		out = append(out, interval{w.From, to})
	}
	return union(out)
}

// AlertKey — ключ оповещения Alertmanager: SHA-256 имени и меток (без
// учёта порядка) в шестнадцатеричном виде. Повторное уведомление того же
// оповещения даёт тот же ключ; хеш, а не сами метки — длина ключа
// постоянна при любом числе меток.
func AlertKey(name string, labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	b.WriteString(name)
	for _, k := range keys {
		b.WriteString("\x00")
		b.WriteString(k)
		b.WriteString("=")
		b.WriteString(labels[k])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}
