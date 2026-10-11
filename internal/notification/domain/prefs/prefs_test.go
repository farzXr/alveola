package prefs

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/domain"
)

// FR-30, 10d/03 (midnightCrossing): окно 22:00–07:00 по Москве
// пересекает полночь и задаётся в местном времени пояса — 23:30 и 06:59
// по Москве внутри, 07:00 (конец не включается) и полдень — снаружи; то же
// окно в другом поясе — другие моменты UTC. Обычное окно 13:00–14:00 —
// From ≤ t < To.
func TestDNDWindow_Contains(t *testing.T) {
	t.Parallel()
	night, err := NewDNDWindow("22:00", "07:00", "Europe/Moscow")
	require.NoError(t, err)
	msk := time.FixedZone("MSK", 3*3600)
	for at, want := range map[time.Time]bool{
		time.Date(2026, 10, 11, 23, 30, 0, 0, msk): true,
		time.Date(2026, 10, 12, 6, 59, 0, 0, msk):  true,
		time.Date(2026, 10, 12, 7, 0, 0, 0, msk):   false,
		time.Date(2026, 10, 12, 12, 0, 0, 0, msk):  false,
		time.Date(2026, 10, 11, 21, 59, 0, 0, msk): false,
	} {
		assert.Equal(t, want, night.Contains(at.UTC()), at)
	}
	vlad, err := NewDNDWindow("22:00", "07:00", "Asia/Vladivostok")
	require.NoError(t, err)
	// 23:30 по Москве — 06:30 во Владивостоке (UTC+10): внутри окна;
	// 21:00 по Москве — 04:00 во Владивостоке: тоже внутри; 07:30 по
	// Москве — 14:30: снаружи.
	assert.True(t, vlad.Contains(time.Date(2026, 10, 11, 23, 30, 0, 0, msk)))
	assert.True(t, vlad.Contains(time.Date(2026, 10, 11, 21, 0, 0, 0, msk)))
	assert.False(t, vlad.Contains(time.Date(2026, 10, 12, 7, 30, 0, 0, msk)))

	lunch, err := NewDNDWindow("13:00", "14:00", "UTC")
	require.NoError(t, err)
	assert.True(t, lunch.Contains(time.Date(2026, 10, 11, 13, 0, 0, 0, time.UTC)))
	assert.False(t, lunch.Contains(time.Date(2026, 10, 11, 14, 0, 0, 0, time.UTC)))
	assert.Equal(t, "13:00", lunch.FromClock())
	assert.Equal(t, "14:00", lunch.ToClock())
}

// Окно без пояса, с поясом сервера или неизвестным — отказ (FR-30: пояс
// обязателен); время не «ЧЧ:ММ» и окно нулевой длины — отказ.
func TestNewDNDWindow_Rejects(t *testing.T) {
	t.Parallel()
	for _, tz := range []string{"", "Local", "Mars/Olympus"} {
		_, err := NewDNDWindow("22:00", "07:00", tz)
		assert.ErrorIs(t, err, ErrBadTimezone, tz)
	}
	for _, c := range []string{"7:00", "24:00", "22:60", "22-00", "ab:cd", "22:00:00"} {
		_, err := NewDNDWindow(c, "07:00", "UTC")
		assert.ErrorIs(t, err, ErrBadClock, c)
	}
	_, err := NewDNDWindow("22:00", "22:00", "UTC")
	assert.ErrorIs(t, err, ErrEmptyWindow)
}

// 10d/03, decisionTable; TC-FR30a-01: вне окна — все включённые каналы;
// в окне некритическое — подавлено с причиной DND_WINDOW по включённым
// каналам; в окне критическое — доставляется ВСЕГДА, одним выбранным
// каналом, даже если он выключен в перечне включённых.
func TestDecide(t *testing.T) {
	t.Parallel()
	w, err := NewDNDWindow("22:00", "07:00", "UTC")
	require.NoError(t, err)
	p := Preferences{EnabledChannels: []domain.Channel{domain.ChannelEmail}, DND: &w,
		CriticalChannelDuringDND: domain.ChannelPush}
	day := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	night := time.Date(2026, 10, 11, 23, 0, 0, 0, time.UTC)

	assert.Equal(t, Decision{Channels: []domain.Channel{domain.ChannelEmail}}, Decide(p, domain.SeverityCritical, day))
	assert.Equal(t, Decision{Channels: []domain.Channel{domain.ChannelEmail}}, Decide(p, domain.SeverityWarning, day))
	assert.Equal(t, Decision{Channels: []domain.Channel{domain.ChannelEmail}, Suppressed: true,
		Reason: domain.SuppressedDNDWindow}, Decide(p, domain.SeverityWarning, night))
	assert.Equal(t, Decision{Channels: []domain.Channel{domain.ChannelPush}, CriticalOverride: true},
		Decide(p, domain.SeverityCritical, night), "TC-FR30a-01: критическое в окне — выбранным каналом")
	assert.Equal(t, Decision{Channels: []domain.Channel{domain.ChannelEmail, domain.ChannelPush}},
		Decide(Default(), domain.SeverityInfo, night), "без окна — всегда")
}

// Нормализация: порядок перечня контракта без повторов, пустой канал
// критических — почта, канал вне перечня — отказ. Required — включённые и
// канал критических при заданном окне. ETag меняется с любым значимым
// полем и не зависит от порядка каналов во входе.
func TestPreferences_NormalizeRequiredETag(t *testing.T) {
	t.Parallel()
	p, err := Preferences{EnabledChannels: []domain.Channel{domain.ChannelPush, domain.ChannelEmail, domain.ChannelPush}}.Normalize()
	require.NoError(t, err)
	assert.Equal(t, []domain.Channel{domain.ChannelEmail, domain.ChannelPush}, p.EnabledChannels)
	assert.Equal(t, domain.ChannelEmail, p.CriticalChannelDuringDND)
	_, err = Preferences{EnabledChannels: []domain.Channel{"FAX"}}.Normalize()
	assert.ErrorIs(t, err, ErrUnknownChannel)

	w, err := NewDNDWindow("22:00", "07:00", "UTC")
	require.NoError(t, err)
	q := Preferences{EnabledChannels: []domain.Channel{domain.ChannelEmail}, CriticalChannelDuringDND: domain.ChannelPush}
	assert.Equal(t, []domain.Channel{domain.ChannelEmail}, q.Required(), "без окна канал критических не нужен")
	q.DND = &w
	assert.Equal(t, []domain.Channel{domain.ChannelEmail, domain.ChannelPush}, q.Required())

	assert.Equal(t, Default().ETag(), Default().ETag())
	assert.NotEqual(t, Default().ETag(), q.ETag())
	r := q
	r.CriticalChannelDuringDND = domain.ChannelEmail
	assert.NotEqual(t, q.ETag(), r.ETag())
	assert.Regexp(t, `^"[0-9a-f]{32}"$`, q.ETag())
}
