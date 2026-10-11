package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// now — 15 октября 2026, 12:00 МСК; окно доступности — с 15 сентября.
var now = time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)

func ptr(t time.Time) *time.Time { return &t }

func incident(impact Impact, from time.Time, to *time.Time) Incident {
	return Incident{ID: uuid.New(), Impact: impact, StartedAt: from, ResolvedAt: to}
}

// window — окно 02:00–03:00 МСК дня d, объявленное за неделю.
func window(d time.Time, preserved bool) MaintenanceWindow {
	from := time.Date(d.Year(), d.Month(), d.Day(), 2, 0, 0, 0, msk)
	w, err := NewMaintenanceWindow(uuid.New(), from, from.Add(time.Hour), "Обновление СУБД", preserved, from.Add(-7*24*time.Hour))
	if err != nil {
		panic(err)
	}
	return w
}

func TestAssess_State(t *testing.T) {
	t.Parallel()
	resolved := incident(ImpactOutage, now.Add(-3*time.Hour), ptr(now.Add(-2*time.Hour)))
	degraded := incident(ImpactDegraded, now.Add(-time.Hour), nil)
	outage := incident(ImpactOutage, now.Add(-10*time.Minute), nil)
	active := MaintenanceWindow{ID: uuid.New(), From: now.Add(-time.Minute), To: now.Add(time.Hour), AnnouncedAt: now.Add(-time.Hour)}
	cases := []struct {
		name      string
		incidents []Incident
		windows   []MaintenanceWindow
		want      State
	}{
		{"нет открытых инцидентов", []Incident{resolved}, nil, StateOperational},
		{"открытая деградация", []Incident{resolved, degraded}, nil, StateDegraded},
		{"открытая недоступность важнее деградации", []Incident{degraded, outage}, nil, StateMajorOutage},
		{"идёт обслуживание", []Incident{degraded}, []MaintenanceWindow{active}, StateMaintenance},
		{"недоступность видна и во время обслуживания", []Incident{outage}, []MaintenanceWindow{active}, StateMajorOutage},
		{"будущее окно состояния не меняет", nil, []MaintenanceWindow{window(now.Add(48*time.Hour), true)}, StateOperational},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, Assess(now, tc.incidents, tc.windows).State)
		})
	}
}

// Простой — объединение интервалов недоступности за 30 суток:
// пересекающиеся инциденты не считаются дважды, деградация не считается
// вовсе, открытый инцидент — до момента оценки, давний — только в
// пределах окна.
func TestAssess_Availability(t *testing.T) {
	t.Parallel()
	a := Assess(now, []Incident{
		incident(ImpactOutage, now.Add(-5*time.Hour), ptr(now.Add(-4*time.Hour))),
		incident(ImpactOutage, now.Add(-4*time.Hour-30*time.Minute), ptr(now.Add(-3*time.Hour-30*time.Minute))),
		incident(ImpactDegraded, now.Add(-10*time.Hour), ptr(now.Add(-time.Hour))),
		incident(ImpactOutage, now.Add(-12*time.Minute), nil),
		incident(ImpactOutage, now.Add(-31*24*time.Hour), ptr(now.Add(-30*24*time.Hour+18*time.Minute))),
	}, nil)
	assert.Equal(t, 90*time.Minute+12*time.Minute+18*time.Minute, a.Downtime)
	assert.InDelta(t, 1-float64(2*time.Hour)/float64(AvailabilityWindow), a.Availability30d, 1e-12)
	assert.Equal(t, StateMajorOutage, a.State)

	assert.InDelta(t, 1.0, Assess(now, nil, nil).Availability30d, 0)
}

// Окно обслуживания по правилам SLA (04-sla.md, раздел 3.1) вычитается из
// простоя; без сохранения доставки критических, без уведомления за 72
// часа или вне 02:00–06:00 МСК — засчитывается.
func TestAssess_MaintenanceExemption(t *testing.T) {
	t.Parallel()
	day := now.Add(-5 * 24 * time.Hour)
	ok := window(day, true)
	outage := incident(ImpactOutage, ok.From.Add(-30*time.Minute), ptr(ok.To.Add(30*time.Minute)))

	assert.Equal(t, time.Hour, Assess(now, []Incident{outage}, []MaintenanceWindow{ok}).Downtime,
		"час окна не засчитан, по получасу до и после — засчитаны")

	noDelivery := window(day, false)
	assert.Equal(t, 2*time.Hour, Assess(now, []Incident{outage}, []MaintenanceWindow{noDelivery}).Downtime)

	late := ok
	late.AnnouncedAt = ok.From.Add(-24 * time.Hour)
	assert.False(t, late.Exempt(), "уведомление меньше чем за 72 часа")
	assert.Equal(t, 2*time.Hour, Assess(now, []Incident{outage}, []MaintenanceWindow{late}).Downtime)

	daytime := ok
	daytime.From, daytime.To = ok.From.Add(10*time.Hour), ok.To.Add(10*time.Hour)
	assert.False(t, daytime.Exempt(), "окно вне 02:00–06:00 МСК")

	cancelled := ok
	cancelled.CancelledAt = ptr(ok.AnnouncedAt.Add(time.Hour))
	assert.False(t, cancelled.Exempt())
}

// Сверх 4 часов в календарный месяц обслуживание засчитывается как
// простой — по порядку окон.
func TestAssess_MaintenanceMonthlyLimit(t *testing.T) {
	t.Parallel()
	var windows []MaintenanceWindow
	var incidents []Incident
	for d := 1; d <= 5; d++ { // пять окон по часу в октябре
		w := window(time.Date(2026, 10, d, 0, 0, 0, 0, msk), true)
		windows = append(windows, w)
		incidents = append(incidents, incident(ImpactOutage, w.From, ptr(w.To)))
	}
	a := Assess(now, incidents, windows)
	assert.Equal(t, time.Hour, a.Downtime, "пятый час октября — простой")
}

func TestNewMaintenanceWindow_Validation(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 10, 20, 2, 0, 0, 0, msk)
	_, err := NewMaintenanceWindow(uuid.New(), from, from, "x", true, now)
	require.ErrorIs(t, err, ErrInvalidWindow)
	_, err = NewMaintenanceWindow(uuid.New(), from, from.Add(5*time.Hour), "x", true, now)
	require.ErrorIs(t, err, ErrInvalidWindow, "длиннее месячного предела")
	_, err = NewMaintenanceWindow(uuid.New(), from, from.Add(time.Hour), "  ", true, now)
	require.ErrorIs(t, err, ErrInvalidWindow)
	w, err := NewMaintenanceWindow(uuid.New(), from, from.Add(4*time.Hour), " Обновление ", true, now)
	require.NoError(t, err)
	assert.Equal(t, "Обновление", w.Description)
	assert.True(t, w.Exempt(), "02:00–06:00 МСК, за пять суток")
}

func TestParseAndDefaults(t *testing.T) {
	t.Parallel()
	s, err := ParseSeverity("sev3")
	require.NoError(t, err)
	assert.Equal(t, SeveritySev3, s)
	_, err = ParseSeverity("p1")
	require.ErrorIs(t, err, ErrInvalidIncident)
	i, err := ParseImpact("Outage")
	require.NoError(t, err)
	assert.Equal(t, ImpactOutage, i)
	_, err = ParseImpact("down")
	require.ErrorIs(t, err, ErrInvalidIncident)
	assert.Equal(t, SeveritySev1, DefaultSeverity(ImpactOutage))
	assert.Equal(t, SeveritySev2, DefaultSeverity(ImpactDegraded))
	_, err = CheckSummary(string(make([]rune, MaxSummary+1)))
	require.ErrorIs(t, err, ErrInvalidIncident)
}

// Ключ оповещения не зависит от порядка меток и различает значения.
func TestAlertKey(t *testing.T) {
	t.Parallel()
	a := AlertKey("AL-GW-AVAIL", map[string]string{"severity": "critical", "status_page": "outage"})
	b := AlertKey("AL-GW-AVAIL", map[string]string{"status_page": "outage", "severity": "critical"})
	c := AlertKey("AL-GW-AVAIL", map[string]string{"status_page": "degraded", "severity": "critical"})
	assert.Equal(t, a, b)
	assert.NotEqual(t, a, c)
	assert.Len(t, a, 64)
}

func TestMonthStart(t *testing.T) {
	t.Parallel()
	// 31 октября, 22:00 UTC — уже 1 ноября по Москве.
	assert.Equal(t, time.Date(2026, 10, 31, 21, 0, 0, 0, time.UTC),
		MonthStart(time.Date(2026, 10, 31, 22, 0, 0, 0, time.UTC)))
}
