// Package prefs — предпочтения оповещений пользователя и решение о
// доставке с учётом окна «Не беспокоить» (C4 L4
// 10d/03-preference-dnd-evaluator.puml; FR-28, FR-30, FR-30a; US-604).
//
// Решение — чистая функция Decide: время передаётся аргументом, потому что
// окно тишины зависит от часов, и тест обязан ими управлять (10d/03,
// Evaluator). Таблица решений (decisionTable):
//
//   - вне окна — все включённые каналы;
//   - в окне, тревога не критическая — подавлена (запись журнала
//     SUPPRESSED с причиной DND_WINDOW, а не отсутствие записи);
//   - в окне, тревога критическая — доставляется ВСЕГДА (FR-30a), одним
//     каналом — выбранным для критических в окне тишины, независимо от
//     перечня включённых. Значения «никуда» в перечне нет.
package prefs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"alveola/internal/notification/domain"
)

// Channels — каналы предпочтений в порядке перечня контракта. SMS (R3)
// выбрать можно, а подтверждённого контакта этого вида на R1 не бывает,
// поэтому настройка с ним отклоняется (Required и проверка контактов).
var Channels = []domain.Channel{domain.ChannelEmail, domain.ChannelPush, domain.ChannelSMS}

// Ошибки настройки.
var (
	// ErrUnknownChannel — канал вне перечня контракта.
	ErrUnknownChannel = errors.New("prefs: неизвестный канал")
	// ErrBadClock — время окна не в формате «ЧЧ:ММ».
	ErrBadClock = errors.New("prefs: время окна — ЧЧ:ММ")
	// ErrBadTimezone — часовой пояс не идентификатор IANA.
	ErrBadTimezone = errors.New("prefs: неизвестный часовой пояс")
	// ErrEmptyWindow — начало окна совпадает с концом.
	ErrEmptyWindow = errors.New("prefs: окно «Не беспокоить» нулевой длины")
)

// DNDWindow — окно «Не беспокоить» (10d/03, DNDWindow): местное время
// начала и конца (минуты от полуночи) в часовом поясе Timezone.
// Часовой пояс обязателен (FR-30): окно 22:00–07:00 без него означало бы
// время сервера, то есть неверное для любого пользователя вне его пояса.
type DNDWindow struct {
	From, To int // минуты от полуночи, 0…1439
	Timezone string
	loc      *time.Location
}

// NewDNDWindow — окно from–to («ЧЧ:ММ») в поясе timezone.
func NewDNDWindow(from, to, timezone string) (DNDWindow, error) {
	f, err := parseClock(from)
	if err != nil {
		return DNDWindow{}, err
	}
	t, err := parseClock(to)
	if err != nil {
		return DNDWindow{}, err
	}
	if f == t {
		return DNDWindow{}, ErrEmptyWindow
	}
	// Пустая строка — UTC у time.LoadLocation, «Local» — пояс сервера:
	// ни то ни другое не пояс пользователя.
	if timezone == "" || timezone == "Local" {
		return DNDWindow{}, ErrBadTimezone
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return DNDWindow{}, fmt.Errorf("%w: %s", ErrBadTimezone, timezone)
	}
	return DNDWindow{From: f, To: t, Timezone: timezone, loc: loc}, nil
}

// parseClock — «ЧЧ:ММ» (00:00–23:59) в минуты от полуночи.
func parseClock(s string) (int, error) {
	h, m, ok := strings.Cut(s, ":")
	if !ok || len(h) != 2 || len(m) != 2 {
		return 0, ErrBadClock
	}
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, ErrBadClock
	}
	return hh*60 + mm, nil
}

// clock — минуты от полуночи в «ЧЧ:ММ».
func clock(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }

// FromClock, ToClock — границы окна в «ЧЧ:ММ».
func (w DNDWindow) FromClock() string { return clock(w.From) }

// ToClock — конец окна в «ЧЧ:ММ».
func (w DNDWindow) ToClock() string { return clock(w.To) }

// Contains — момент t внутри окна в местном времени пояса окна; конец не
// включается. Окно, пересекающее полночь (22:00–07:00), — t ≥ From или
// t < To (10d/03, midnightCrossing): наивное From ≤ t < To дало бы пустое
// окно и молча отключило бы режим тишины.
func (w DNDWindow) Contains(t time.Time) bool {
	loc := w.loc
	if loc == nil {
		var err error
		if loc, err = time.LoadLocation(w.Timezone); err != nil {
			return false
		}
	}
	local := t.In(loc)
	m := local.Hour()*60 + local.Minute()
	if w.From < w.To {
		return m >= w.From && m < w.To
	}
	return m >= w.From || m < w.To
}

// Preferences — предпочтения оповещений пользователя (10d/03,
// Preferences; NOTIFICATION_PREFERENCES).
type Preferences struct {
	// EnabledChannels — включённые каналы (порядок перечня контракта).
	EnabledChannels []domain.Channel
	// DND — окно «Не беспокоить»; nil — не задано.
	DND *DNDWindow
	// CriticalChannelDuringDND — канал критического оповещения в окне
	// тишины; значения «не доставлять» нет (FR-30a).
	CriticalChannelDuringDND domain.Channel
}

// Default — предпочтения пользователя, ни разу их не менявшего: все
// каналы, которые есть на R1 (почта и push), без окна тишины, критические
// в окне — почтой (гарантированный канал любого тарифа). Совпадает с
// доставкой до задачи R1.6.4: адрес учётной записи и каждая подтверждённая
// подписка push.
func Default() Preferences {
	return Preferences{EnabledChannels: []domain.Channel{domain.ChannelEmail, domain.ChannelPush},
		CriticalChannelDuringDND: domain.ChannelEmail}
}

// Normalize — каналы без повторов в порядке перечня контракта и канал
// критических по умолчанию (пусто — почта, как CHANNEL_UNSPECIFIED .proto).
// Канал вне перечня — ErrUnknownChannel.
func (p Preferences) Normalize() (Preferences, error) {
	out := Preferences{DND: p.DND, CriticalChannelDuringDND: p.CriticalChannelDuringDND}
	for _, c := range Channels {
		if slices.Contains(p.EnabledChannels, c) {
			out.EnabledChannels = append(out.EnabledChannels, c)
		}
	}
	for _, c := range p.EnabledChannels {
		if !slices.Contains(Channels, c) {
			return Preferences{}, fmt.Errorf("%w: %s", ErrUnknownChannel, c)
		}
	}
	if out.EnabledChannels == nil {
		out.EnabledChannels = []domain.Channel{}
	}
	if out.CriticalChannelDuringDND == "" {
		out.CriticalChannelDuringDND = domain.ChannelEmail
	}
	if !slices.Contains(Channels, out.CriticalChannelDuringDND) {
		return Preferences{}, fmt.Errorf("%w: %s", ErrUnknownChannel, out.CriticalChannelDuringDND)
	}
	return out, nil
}

// Allows — канал включён.
func (p Preferences) Allows(c domain.Channel) bool { return slices.Contains(p.EnabledChannels, c) }

// Required — каналы, для которых у пользователя обязан быть подтверждённый
// контакт: включённые и канал критических в окне тишины (если окно
// задано). Настройка, называющая канал без контакта, отклоняется:
// оповещение по нему было бы некуда доставить (контракт
// updateNotificationPreferences, ответ 400).
func (p Preferences) Required() []domain.Channel {
	out := slices.Clone(p.EnabledChannels)
	if p.DND != nil && !slices.Contains(out, p.CriticalChannelDuringDND) {
		out = append(out, p.CriticalChannelDuringDND)
	}
	return out
}

// ETag — версия предпочтений для If-Match: хеш значимых полей, а не
// момент изменения (00-conventions.md, раздел 14).
func (p Preferences) ETag() string {
	chs := make([]string, len(p.EnabledChannels))
	for i, c := range p.EnabledChannels {
		chs[i] = string(c)
	}
	dnd := "-"
	if p.DND != nil {
		dnd = p.DND.FromClock() + "-" + p.DND.ToClock() + "@" + p.DND.Timezone
	}
	sum := sha256.Sum256([]byte(strings.Join(chs, ",") + "|" + dnd + "|" + string(p.CriticalChannelDuringDND)))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// Decision — решение о доставке оповещения адресату (10d/03, Decision).
type Decision struct {
	// Channels — каналы доставки; при Suppressed — включённые каналы, по
	// которым сообщение подавлено (записи журнала SUPPRESSED).
	Channels []domain.Channel
	// Suppressed — оповещение подавлено окном тишины.
	Suppressed bool
	// Reason — причина подавления (DND_WINDOW).
	Reason domain.SuppressionReason
	// CriticalOverride — критическое оповещение в окне тишины: один
	// выбранный канал вместо включённых (10d/03, channelOverrideRule).
	CriticalOverride bool
}

// Decide — решение о доставке оповещения с критичностью sev в момент at
// по предпочтениям p (10d/03, decisionTable).
func Decide(p Preferences, sev domain.Severity, at time.Time) Decision {
	inWindow := p.DND != nil && p.DND.Contains(at)
	switch {
	case !inWindow:
		return Decision{Channels: slices.Clone(p.EnabledChannels)}
	case sev == domain.SeverityCritical:
		return Decision{Channels: []domain.Channel{p.CriticalChannelDuringDND}, CriticalOverride: true}
	default:
		return Decision{Channels: slices.Clone(p.EnabledChannels), Suppressed: true, Reason: domain.SuppressedDNDWindow}
	}
}
